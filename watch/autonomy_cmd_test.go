package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/readiness"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/up"
)

func TestAutonomySetupHonorsConfirmationAndRepoBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	before := `{"dispatch":{"repos":[{"repo":"other/legacy","dir":"/other","session":"work","future":42}]}}`
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := setupFixture(path, &out)
	h.input = strings.NewReader("n\n")
	args := []string{"--mode", "eligible-automerge", "--agent", "claude", "--capacity", "2"}
	if code := h.setup(args); code != 0 || !strings.Contains(out.String(), "Preview") {
		t.Fatalf("decline: %d %s", code, &out)
	}
	got, _ := os.ReadFile(path)
	if string(got) != before {
		t.Fatal("decline changed config")
	}
	out.Reset()
	h.terminal = false
	if code := h.setup(args); code != 2 || !strings.Contains(out.String(), "confirmation required: rerun with --yes") {
		t.Fatalf("pipe: %d %s", code, &out)
	}
	out.Reset()
	h.start = func(string) error { return errors.New("tmux unavailable") }
	if code := h.setup(append(args, "--yes")); code != 1 {
		t.Fatalf("unexpected success: %s", &out)
	}
	for _, msg := range []string{"applied:", "not applied:", "tmux unavailable", "other/legacy", "cenci automerge on", "cenci dispatch plan-refined on"} {
		if !strings.Contains(out.String(), msg) {
			t.Errorf("missing %q: %s", msg, &out)
		}
	}
	merge, _ := dispatch.QueryAutomergeEnabled(path)
	plan, _ := dispatch.QueryPlanRefined(path)
	if merge || plan {
		t.Fatal("widened legacy repo policy")
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil || len(cfg.Repos) != 2 || string(cfg.Repos[1].Mode) != `"eligible-automerge"` {
		t.Fatalf("bad local choices: %+v %v", cfg, err)
	}
	if history, err := dispatch.Onboarding(path, "o/r"); err != nil || history != "" {
		t.Fatalf("startup failure recorded success: %q %v", history, err)
	}
	out.Reset()
	h.sandbox = true
	if code := h.setup(append(args, "--yes")); code != 1 || !strings.Contains(out.String(), "result: not configured (run on the host)") {
		t.Fatalf("sandbox: %d %s", code, &out)
	}
	after, _ := os.ReadFile(path)
	h.input = strings.NewReader("")
	h.terminal = true
	h.sandbox = false
	if code := h.setup(args); code != 1 {
		t.Fatalf("expected refusal on EOF: %d", code)
	}
	got, _ = os.ReadFile(path)
	if !bytes.Equal(got, after) {
		t.Fatal("EOF changed config")
	}
}

// A confirmation typed without a trailing newline arrives together with io.EOF
// and must still be honoured; only an empty read is "input ended".
func TestSetupAcceptsConfirmationEndingAtEOF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--mode", "pr-only", "--agent", "claude", "--capacity", "1"}
	var out bytes.Buffer
	h := setupFixture(path, &out)
	h.input = strings.NewReader("y")
	if code := h.setup(args); code != 0 || !strings.Contains(out.String(), "applied:") {
		t.Fatalf("final line without newline refused: %d %s", code, &out)
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil || len(cfg.Repos) != 1 {
		t.Fatalf("confirmation was not applied: %+v %v", cfg, err)
	}

	out.Reset()
	h.input = strings.NewReader("")
	if code := h.setup(args); code != 1 || !strings.Contains(out.String(), "input ended before confirmation") {
		t.Fatalf("empty input accepted: %d %s", code, &out)
	}
}

func setupFixture(path string, out *bytes.Buffer) setupHost {
	return setupHost{
		config: path, stdout: out, stderr: out, input: strings.NewReader(""), terminal: true,
		identity:    func() (dispatch.RepoIdentity, error) { return dispatch.RepoIdentity{Repo: "o/r", Dir: "/work"}, nil },
		policy:      func(dispatch.RepoIdentity) readiness.Policy { return readiness.Policy{Lean: true, Merge: true} },
		start:       func(string) error { return nil },
		tmuxConfig:  func() error { return nil },
		support:     func(string) error { return nil },
		activeRepos: func() ([]string, error) { return nil, nil },
		report:      func(string, dispatch.RepoIdentity) readiness.Report { return readiness.Report{Mode: "PR-only"} },
	}
}

func TestSetupStageOnlyUpdateAndClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	before := `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"work","mode":"eligible-automerge","agent":"claude","concurrencyCap":4}]}}`
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := setupFixture(path, &out)
	args := []string{"--plan-agent", "codex", "--implement-agent", "claude", "--yes"}
	h.sandbox = true
	if code := h.setup(args); code != 1 || !strings.Contains(out.String(), "cenci autonomy setup --plan-agent codex --implement-agent claude --yes") {
		t.Fatal(code, &out)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != before {
		t.Fatal("sandbox changed host choices", err)
	}
	h.sandbox = false
	if code := h.setup(args); code != 0 {
		t.Fatal(code, &out)
	}
	r := readiness.Summary(path, dispatch.RepoIdentity{Repo: "o/r", Dir: "/work"})
	if r.PlanAgent != "codex" || r.ImplementAgent != "claude" || r.LocalMode != "eligible-automerge" {
		t.Fatalf("status: %+v", r)
	}
	if code := h.setup([]string{"--plan-agent", "inherit", "--yes"}); code != 0 {
		t.Fatal(code, &out)
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil || len(cfg.Repos) != 1 {
		t.Fatalf("config: %+v %v", cfg, err)
	}
	entry := cfg.Repos[0]
	if entry.PlanAgent != nil || string(entry.ImplementAgent) != `"claude"` || *entry.ConcurrencyCap != 4 ||
		string(entry.Mode) != `"eligible-automerge"` || !strings.EqualFold(entry.Session, "work") ||
		cfg.PlanRefined || cfg.LoopEnabled {
		t.Fatalf("unrelated choices changed: %+v", cfg)
	}
	if merge, err := dispatch.QueryAutomergeEnabled(path); err != nil || merge {
		t.Fatal("client selection changed automerge", merge, err)
	}
}
func TestSetupFreshHostsDeclineAndIndependentCapacity(t *testing.T) {
	var out bytes.Buffer
	root := t.TempDir()
	shared := filepath.Join(root, ".cenci", "config.json")
	if err := os.MkdirAll(filepath.Dir(shared), 0700); err != nil {
		t.Fatal(err)
	}
	repoConfig := []byte(`{"configureOffered":["dispatchEnroll"],"planning":{"autonomy":"lean"}}`)
	if err := os.WriteFile(shared, repoConfig, 0600); err != nil {
		t.Fatal(err)
	}
	first := setupFixture(filepath.Join(t.TempDir(), "config.json"), &out)
	second := setupFixture(filepath.Join(t.TempDir(), "config.json"), &out)
	id := func() (dispatch.RepoIdentity, error) { return dispatch.RepoIdentity{Repo: "o/r", Dir: root}, nil }
	first.identity = id
	second.identity = id
	if code := second.setup([]string{"--decline"}); code != 0 {
		t.Fatal(code, &out)
	}
	if state, _ := dispatch.Onboarding(second.config, "o/r"); state != "declined" {
		t.Fatal("missing local decline")
	}
	if state, _ := dispatch.Onboarding(first.config, "o/r"); state != "" {
		t.Fatal("decline reached first host")
	}
	args := []string{"--yes", "--mode", "pr-only", "--agent", "claude", "--capacity", "1"}
	if code := first.setup(args); code != 0 {
		t.Fatal(code, &out)
	}
	data, _ := os.ReadFile(first.config)
	if !strings.Contains(string(data), `"planRefined": true`) {
		t.Fatal("safe planning switch stayed disabled")
	}
	if merge, _ := dispatch.QueryAutomergeEnabled(first.config); merge {
		t.Fatal("PR-only enabled merge")
	}
	out.Reset()
	if code := first.setup(args); code != 0 || !strings.Contains(out.String(), "no changes") {
		t.Fatalf("second invocation %d: %s", code, &out)
	}
	same, _ := os.ReadFile(first.config)
	if !bytes.Equal(data, same) {
		t.Fatal("idempotent run changed bytes")
	}
	if code := second.setup([]string{"--yes", "--mode", "eligible-automerge", "--agent", "codex", "--capacity", "3"}); code != 0 {
		t.Fatal(code, &out)
	}
	cfg, err := dispatch.LoadConfig(second.config)
	if err != nil || len(cfg.Repos) != 1 || *cfg.Repos[0].ConcurrencyCap != 3 || string(cfg.Repos[0].Agent) != `"codex"` {
		t.Fatalf("second profile %+v %v", cfg, err)
	}
	if merge, _ := dispatch.QueryAutomergeEnabled(second.config); !merge {
		t.Fatal("independent host failed to enable merge")
	}
	same, _ = os.ReadFile(first.config)
	if !bytes.Equal(data, same) {
		t.Fatal("second host changed first profile")
	}
	got, _ := os.ReadFile(shared)
	if !bytes.Equal(repoConfig, got) {
		t.Fatal("setup edited committed controls")
	}
}

type brokenPreview struct{}

func (brokenPreview) Write([]byte) (int, error) { return 0, errors.New("output closed") }

func TestSetupFailsBeforeWritingUnpresentedOrInvalidChoices(t *testing.T) {
	var out bytes.Buffer
	path := filepath.Join(t.TempDir(), "config.json")
	h := setupFixture(path, &out)
	h.stdout = brokenPreview{}
	if code := h.setup([]string{"--yes", "--mode", "pr-only", "--agent", "claude", "--capacity", "2"}); code != 1 {
		t.Fatalf("closed output accepted: %d", code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unpresented preview wrote config")
	}
	h.stdout = &out
	out.Reset()
	if code := h.setup([]string{"--yes", "--agent", "claude", "--capacity", "1"}); code != 2 || !strings.Contains(out.String(), "--mode") {
		t.Fatalf("missing mode %d %s", code, &out)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if code := h.setup([]string{"--decline"}); code != 1 {
		t.Fatalf("truncated file treated as first run: %s", &out)
	}
	if got, _ := os.ReadFile(path); len(got) != 0 {
		t.Fatal("truncated config overwritten")
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if code := h.setup([]string{"--decline"}); code != 1 || !strings.Contains(out.String(), "config unreadable") {
		t.Fatalf("malformed config %d %s", code, &out)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "{" {
		t.Fatal("corrupt config overwritten")
	}
}
func TestSetupTimedOutConfirmationLeavesConfigAbsent(t *testing.T) {
	var out bytes.Buffer
	h := setupFixture(filepath.Join(t.TempDir(), "config.json"), &out)
	input, writer := io.Pipe()
	defer func() { _ = input.Close(); _ = writer.Close() }()
	h.input = input
	h.promptTimeout = time.Millisecond
	code := h.setup([]string{"--mode", "off", "--agent", "claude", "--capacity", "1"})
	if code != 1 || !strings.Contains(out.String(), "confirmation timed out") {
		t.Fatalf("timeout %d %s", code, &out)
	}
	if _, err := os.Stat(h.config); !os.IsNotExist(err) {
		t.Fatal("timed-out prompt wrote config")
	}
}
func TestSetupPreservesValidAlternateEnrollmentAndSession(t *testing.T) {
	checkout := t.TempDir()
	for _, args := range [][]string{{"init", checkout}, {"-C", checkout, "remote", "add", "origin", "https://github.com/o/r.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	alias := filepath.Join(t.TempDir(), "custom-checkout")
	if err := os.Symlink(checkout, alias); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := setupFixture(filepath.Join(t.TempDir(), "config.json"), &out)
	if _, _, err := dispatch.EnrollRepo(h.config, dispatch.RepoIdentity{Repo: "o/r", Dir: alias}, "custom-session"); err != nil {
		t.Fatal(err)
	}
	if code := h.setup([]string{"--yes", "--mode", "off", "--agent", "claude", "--capacity", "2"}); code != 0 {
		t.Fatal(code, &out)
	}
	saved, err := dispatch.QueryEnrollment(h.config, "o/r")
	if err != nil || saved.Dir != alias || saved.Session != "custom-session" {
		t.Fatalf("changed valid enrollment %+v %v", saved, err)
	}
}
func TestSetupRefusesStaleRunnersAndPersistsOnlyLocalRevocation(t *testing.T) {
	var out bytes.Buffer
	h := setupFixture(filepath.Join(t.TempDir(), "config.json"), &out)
	var checked []string
	h.support = func(scope string) error {
		checked = append(checked, scope)
		return errors.New("restart the old runner")
	}
	args := []string{"--yes", "--mode", "eligible-automerge", "--agent", "claude", "--capacity", "2"}
	if code := h.setup(args); code != 1 || !strings.Contains(out.String(), "restart the old runner") {
		t.Fatalf("old runner %d %s", code, &out)
	}
	if len(checked) != 1 || checked[0] != "" {
		t.Fatalf("fleet enable checked scopes %q", checked)
	}
	if _, err := os.Stat(h.config); !os.IsNotExist(err) {
		t.Fatal("old runner enabled")
	}
	args[2] = "off"
	if code := h.setup(args); code != 1 {
		t.Fatal("old runner enrolled disabled repo")
	}
	if _, err := os.Stat(h.config); !os.IsNotExist(err) {
		t.Fatal("old daemon would see legacy enrollment")
	}
	before := `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"","mode":"eligible-automerge","agent":"codex","concurrencyCap":0}]}}`
	if err := os.WriteFile(h.config, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := h.setup(args); code != 1 || !strings.Contains(out.String(), "local revocation recorded") {
		t.Fatalf("revocation %d %s", code, &out)
	}
	cfg, err := dispatch.LoadConfig(h.config)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repos[0]
	if string(r.Mode) != `"off"` || r.Session != "" || *r.ConcurrencyCap != 0 || string(r.Agent) != `"codex"` {
		t.Fatalf("old runner acquired new permissions: %+v", r)
	}
	if checked[len(checked)-1] != "o/r" {
		t.Fatalf("unexpected revocation scope %q", checked)
	}
	if entry, _ := dispatch.Onboarding(h.config, "o/r"); entry != "" {
		t.Fatal("reported stale runtime as configured")
	}
}
func TestSetupWithholdsFleetMergeForArmedUnenrolledRepo(t *testing.T) {
	var out bytes.Buffer
	h := setupFixture(filepath.Join(t.TempDir(), "config.json"), &out)
	h.activeRepos = func() ([]string, error) { return []string{"other/armed"}, nil }
	if code := h.setup([]string{"--yes", "--mode", "eligible-automerge", "--agent", "claude", "--capacity", "1"}); code != 0 {
		t.Fatal(code, &out)
	}
	if !strings.Contains(out.String(), "other/armed (armed, unenrolled)") || !strings.Contains(out.String(), "cenci automerge on") {
		t.Fatalf("missing blast radius: %s", &out)
	}
	enabled, err := dispatch.QueryAutomergeEnabled(h.config)
	if err != nil || enabled {
		t.Fatalf("fleet widened %v %v", enabled, err)
	}
}

// tmuxGateFixture is a setup host whose tmux-config seam is the real
// up.CheckConfig over tmuxConf, with separate stdout and stderr buffers, a
// pre-existing host config, and counters for the tmux check and the session
// start.
type tmuxGateFixture struct {
	host           setupHost
	stdout, stderr *bytes.Buffer
	before         string
	checks, starts int
}

const tmuxGateBaseline = `{"dispatch":{"repos":[{"repo":"other/legacy","dir":"/other","session":"work"}]}}`

func newTmuxGateFixture(t *testing.T, tmuxConf, baseline string) *tmuxGateFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(baseline), 0600); err != nil {
		t.Fatal(err)
	}
	f := &tmuxGateFixture{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, before: baseline}
	f.host = setupFixture(path, f.stdout)
	f.host.stderr = f.stderr
	f.host.tmuxConfig = func() error { f.checks++; return up.CheckConfig(tmuxConf) }
	f.host.start = func(string) error { f.starts++; return nil }
	return f
}

func (f *tmuxGateFixture) assertConfigUnchanged(t *testing.T) {
	t.Helper()
	got, err := os.ReadFile(f.host.config)
	if err != nil || string(got) != f.before {
		t.Errorf("host config changed: %q %v", got, err)
	}
}

func (f *tmuxGateFixture) assertRefused(t *testing.T, code int, wantStderr string) {
	t.Helper()
	if code != 1 {
		t.Fatalf("exit code = %d, want 1\nstdout: %s\nstderr: %s", code, f.stdout, f.stderr)
	}
	f.assertConfigUnchanged(t)
	for _, banned := range []string{"applied:", "not applied:", "Preview", "Apply this setup?"} {
		if strings.Contains(f.stdout.String(), banned) {
			t.Errorf("stdout contains %q after a refusal:\n%s", banned, f.stdout)
		}
	}
	if !strings.Contains(f.stderr.String(), wantStderr) {
		t.Errorf("stderr lacks %q:\n%s", wantStderr, f.stderr)
	}
	if f.starts != 0 {
		t.Errorf("session start ran %d times after a refusal", f.starts)
	}
}

func TestSetupRefusesMissingTmuxConfigBeforeAnyChange(t *testing.T) {
	for _, mode := range []string{"pr-only", "eligible-automerge"} {
		t.Run(mode, func(t *testing.T) {
			f := newTmuxGateFixture(t, filepath.Join(t.TempDir(), "absent", "tmux.conf"), tmuxGateBaseline)

			code := f.host.setup([]string{"--mode", mode, "--agent", "claude", "--capacity", "1", "--yes"})

			f.assertRefused(t, code, "cenci-installer tmux-defaults")
			if f.checks != 1 {
				t.Errorf("tmux config checks = %d, want 1", f.checks)
			}
		})
	}
}

// The interactive path asks for the mode, client, planning client,
// implementation client and capacity first; the refusal follows the last
// answer and precedes both the Preview block and the apply prompt.
func TestSetupRefusesMissingTmuxConfigAfterInteractiveAnswers(t *testing.T) {
	for _, mode := range []string{"pr-only", "eligible-automerge"} {
		t.Run(mode, func(t *testing.T) {
			f := newTmuxGateFixture(t, filepath.Join(t.TempDir(), "absent", "tmux.conf"), tmuxGateBaseline)
			f.host.input = strings.NewReader(mode + "\nclaude\ninherit\ninherit\n1\ny\n")

			code := f.host.setup(nil)

			f.assertRefused(t, code, "cenci-installer tmux-defaults")
			for _, answered := range []string{"Mode (", "Client (", "Planning client (", "Implementation client (", "Repo capacity ["} {
				if !strings.Contains(f.stdout.String(), answered) {
					t.Errorf("the %q prompt never ran, so the refusal did not follow the answers:\n%s", answered, f.stdout)
				}
			}
		})
	}
}

func TestSetupRefusesUncheckableTmuxConfigBeforeAnyChange(t *testing.T) {
	// A regular file as the parent makes the stat fail with ENOTDIR, which is not
	// fs.ErrNotExist and does not depend on running as a non-root user.
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	f := newTmuxGateFixture(t, filepath.Join(parent, "tmux.conf"), tmuxGateBaseline)

	code := f.host.setup([]string{"--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes"})

	f.assertRefused(t, code, "checking the tmux config")
	if strings.Contains(f.stderr.String(), "is missing") {
		t.Errorf("an unreadable path was reported as missing:\n%s", f.stderr)
	}
}

// Presence is all `cenci up` requires, so a modified or unmanaged file passes
// the preflight and setup proceeds to the Preview.
func TestSetupProceedsWhenTmuxConfigIsAnUnmanagedFile(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(conf, []byte("set -g mouse on\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := newTmuxGateFixture(t, conf, tmuxGateBaseline)

	code := f.host.setup([]string{"--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes"})

	if code != 0 || !strings.Contains(f.stdout.String(), "Preview") {
		t.Fatalf("exit code = %d, want 0 with a Preview\nstdout: %s\nstderr: %s", code, f.stdout, f.stderr)
	}
	if f.checks != 1 || f.starts != 1 {
		t.Errorf("checks = %d, starts = %d, want 1 and 1", f.checks, f.starts)
	}
}

// Only an active mode starts a session, so the preflight must not run for
// `off`, a stages-only change, `--decline` or a sandbox run.
func TestSetupDoesNotCheckTmuxConfigWhenNoSessionStarts(t *testing.T) {
	enrolled := `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"work","mode":"eligible-automerge","agent":"claude","concurrencyCap":4}]}}`
	cases := []struct {
		name     string
		baseline string
		args     []string
		sandbox  bool
		wantCode int
		want     string
	}{
		{"off", tmuxGateBaseline, []string{"--mode", "off", "--agent", "claude", "--capacity", "1", "--yes"}, false, 0, "applied:"},
		{"stages-only", enrolled, []string{"--plan-agent", "codex", "--implement-agent", "claude", "--yes"}, false, 0, "applied:"},
		{"decline", tmuxGateBaseline, []string{"--decline"}, false, 0, "onboarding: declined"},
		{"sandbox", tmuxGateBaseline, []string{"--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes"}, true, 1, "result: not configured (run on the host)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTmuxGateFixture(t, filepath.Join(t.TempDir(), "absent", "tmux.conf"), tc.baseline)
			f.host.sandbox = tc.sandbox

			code := f.host.setup(tc.args)

			if code != tc.wantCode || !strings.Contains(f.stdout.String(), tc.want) {
				t.Fatalf("exit code = %d, want %d with %q\nstdout: %s\nstderr: %s", code, tc.wantCode, tc.want, f.stdout, f.stderr)
			}
			if f.checks != 0 {
				t.Errorf("tmux config checked %d times for a run that starts no session", f.checks)
			}
			if f.starts != 0 {
				t.Errorf("session start ran %d times", f.starts)
			}
		})
	}
}

// A setup that wrote config and then cannot start the session exits 1, even
// when the start error is the missing tmux config the preflight normally
// catches first (for example, the file vanished between the check and the start).
func TestSetupExitsOneWhenSessionStartReportsMissingTmuxConfigAfterApply(t *testing.T) {
	var out bytes.Buffer
	path := filepath.Join(t.TempDir(), "config.json")
	h := setupFixture(path, &out)
	h.start = func(string) error {
		return fmt.Errorf("%w: /x/tmux.conf does not exist", up.ErrConfigMissing)
	}

	code := h.setup([]string{"--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes"})

	if code != 1 {
		t.Fatalf("exit code = %d, want 1\n%s", code, &out)
	}
	for _, want := range []string{"not applied: start session and daemon", up.ErrConfigMissing.Error()} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, &out)
		}
	}
	if !regexp.MustCompile(`(?m)^applied: `).MatchString(out.String()) {
		t.Errorf("no applied: line for the config write that preceded the failed start:\n%s", &out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("config was not written before the failed start: %v\n%s", err, &out)
	}
	if !regexp.MustCompile(`"mode":\s*"pr-only"`).Match(data) {
		t.Errorf("config lacks the pr-only mode: %s", data)
	}
	if strings.Contains(out.String(), "\napplied: start session and daemon") {
		t.Errorf("a failed start was reported as applied:\n%s", &out)
	}
}

// -- partial-apply points and repo boundaries (#1666) ---------------------------

// setupChangeLine matches one planned config change in the Preview block, such as
// `dispatch.repos[o/r].mode = "pr-only"`.
var setupChangeLine = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\[\]/-]* = `)

// plannedSetupChanges returns the change lines printed between `Preview` and the
// first `ensure:` or result line.
func plannedSetupChanges(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(out, "\n")
	start := -1
	for i, line := range lines {
		if line == "Preview" {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("no Preview block in:\n%s", out)
	}
	var changes []string
	for _, line := range lines[start+1:] {
		if strings.HasPrefix(line, "ensure:") || strings.HasPrefix(line, "applied:") || strings.HasPrefix(line, "not applied:") {
			break
		}
		if setupChangeLine.MatchString(line) {
			changes = append(changes, line)
		}
	}
	if len(changes) == 0 {
		t.Fatalf("no planned change in the Preview block of:\n%s", out)
	}
	return changes
}

// assertNoModeAfterResult requires that no line starting with `mode:` follows the
// first `applied:`/`not applied:` line. The preamble `mode:` line before it stays,
// and its presence keeps this check from passing on output that has no mode line at all.
func assertNoModeAfterResult(t *testing.T, out string) {
	t.Helper()
	lines := strings.Split(out, "\n")
	first := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "applied:") || strings.HasPrefix(line, "not applied:") {
			first = i
			break
		}
	}
	if first < 0 {
		t.Fatalf("no applied:/not applied: line in:\n%s", out)
	}
	preamble := false
	for _, line := range lines[:first] {
		preamble = preamble || strings.HasPrefix(line, "mode:")
	}
	if !preamble {
		t.Fatalf("no preamble mode: line before the first result line, so this check proves nothing:\n%s", out)
	}
	for _, line := range lines[first:] {
		if strings.HasPrefix(line, "mode:") {
			t.Errorf("result line %q follows an applied:/not applied: line:\n%s", line, out)
		}
	}
}

func hasLine(out, want string) bool {
	for _, line := range strings.Split(out, "\n") {
		if line == want {
			return true
		}
	}
	return false
}

// compactRepoEntry returns the dispatch.repos[] element of repo in the config at
// path with its whitespace removed: the writer re-indents the whole file, but
// RawMessage elements keep their key order and scalar spellings.
func compactRepoEntry(t *testing.T, path, repo string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top struct{ Dispatch struct{ Repos []json.RawMessage } }
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("config %s: %v", data, err)
	}
	for _, raw := range top.Dispatch.Repos {
		var named struct{ Repo string }
		if err := json.Unmarshal(raw, &named); err != nil {
			t.Fatal(err)
		}
		if named.Repo == repo {
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				t.Fatal(err)
			}
			return compact.String()
		}
	}
	t.Fatalf("no dispatch.repos entry for %s in %s", repo, data)
	return ""
}

// touchConfig is a concurrent writer: it adds one top-level key to the config at path.
func touchConfig(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	top := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &top); err != nil {
		return err
	}
	top["touched"] = json.RawMessage(`true`)
	data, err = json.Marshal(top)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func writeSetupConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

var setupPROnlyArgs = []string{"--mode", "pr-only", "--agent", "claude", "--capacity", "1", "--yes"}

func TestSetupStaleConfigWriteAppliesNothingAndKeepsTheConcurrentWrite(t *testing.T) {
	var out bytes.Buffer
	path := writeSetupConfig(t, `{}`)
	h := setupFixture(path, &out)
	var concurrent []byte
	supportCalls, starts := 0, 0
	h.support = func(string) error {
		supportCalls++
		if supportCalls == 1 {
			concurrent = []byte(`{"dispatch":{"repos":[{"repo":"other/legacy","dir":"/other","session":"work"}]}}`)
			return os.WriteFile(path, concurrent, 0600)
		}
		return nil
	}
	h.start = func(string) error { starts++; return nil }

	code := h.setup(setupPROnlyArgs)

	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, &out)
	}
	for _, change := range plannedSetupChanges(t, out.String()) {
		if !hasLine(out.String(), "not applied: "+change) {
			t.Errorf("planned change %q was not reported as not applied:\n%s", change, &out)
		}
	}
	if !hasLine(out.String(), "not applied: start session and daemon") {
		t.Errorf("the session start was not reported as not applied:\n%s", &out)
	}
	if regexp.MustCompile(`(?m)^applied:`).MatchString(out.String()) || starts != 0 {
		t.Errorf("a refused apply reported or ran a step (starts %d):\n%s", starts, &out)
	}
	assertNoModeAfterResult(t, out.String())
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, concurrent) {
		t.Errorf("config is not byte-identical to the file right before Apply:\nwant %s\ngot  %s (%v)", concurrent, got, err)
	}
}

func TestSetupSessionStartFailureAppliesTheConfigAndHoldsTheOnboardingOffer(t *testing.T) {
	var out bytes.Buffer
	path := filepath.Join(t.TempDir(), "config.json")
	h := setupFixture(path, &out)
	h.start = func(string) error { return errors.New("tmux unavailable") }

	code := h.setup(setupPROnlyArgs)

	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, &out)
	}
	changes := plannedSetupChanges(t, out.String())
	offer := changes[len(changes)-1]
	if !strings.HasPrefix(offer, "onboarding.o/r = ") {
		t.Fatalf("last planned change %q is not the onboarding offer", offer)
	}
	for _, change := range changes[:len(changes)-1] {
		if !hasLine(out.String(), "applied: "+change) {
			t.Errorf("committed change %q was not reported as applied:\n%s", change, &out)
		}
	}
	for _, want := range []string{"not applied: start session and daemon", "not applied: " + offer} {
		if !hasLine(out.String(), want) {
			t.Errorf("no line %q in:\n%s", want, &out)
		}
	}
	for _, banned := range []string{"applied: start session and daemon", "applied: " + offer} {
		if hasLine(out.String(), banned) {
			t.Errorf("line %q reports a step that did not happen:\n%s", banned, &out)
		}
	}
	assertNoModeAfterResult(t, out.String())
	if state, err := dispatch.Onboarding(path, "o/r"); err != nil || state != "" {
		t.Errorf("onboarding recorded %q (%v) although the session never started", state, err)
	}
	if cfg, err := dispatch.LoadConfig(path); err != nil || len(cfg.Repos) != 1 || string(cfg.Repos[0].Mode) != `"pr-only"` {
		t.Errorf("local choices were not committed: %+v %v", cfg, err)
	}
}

func TestSetupOfferWriteFailureAfterStartIsNotApplied(t *testing.T) {
	var out bytes.Buffer
	path := filepath.Join(t.TempDir(), "config.json")
	h := setupFixture(path, &out)
	h.start = func(string) error { return touchConfig(path) }

	code := h.setup(setupPROnlyArgs)

	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, &out)
	}
	changes := plannedSetupChanges(t, out.String())
	offer := changes[len(changes)-1]
	for _, change := range changes[:len(changes)-1] {
		if !hasLine(out.String(), "applied: "+change) {
			t.Errorf("committed change %q was not reported as applied:\n%s", change, &out)
		}
	}
	for _, want := range []string{"applied: start session and daemon", "not applied: " + offer} {
		if !hasLine(out.String(), want) {
			t.Errorf("no line %q in:\n%s", want, &out)
		}
	}
	if hasLine(out.String(), "applied: "+offer) {
		t.Errorf("the failed offer write was reported as applied:\n%s", &out)
	}
	assertNoModeAfterResult(t, out.String())
	if state, _ := dispatch.Onboarding(path, "o/r"); state != "" {
		t.Errorf("onboarding recorded %q although its write failed", state)
	}
}

func TestSetupOfferOnlyChangeFailsAsNotAppliedThenRecordsOnRerun(t *testing.T) {
	const offer = `onboarding.o/r = "configured"`
	path := writeSetupConfig(t, `{"dispatch":{"daemonInterval":"5m","loopEnabled":true,"planRefined":true,"repos":[{"repo":"o/r","dir":"/work","session":"cenci","mode":"pr-only","agent":"claude","concurrencyCap":1}]}}`)
	var out bytes.Buffer
	h := setupFixture(path, &out)
	h.start = func(string) error { return touchConfig(path) }

	code := h.setup(setupPROnlyArgs)

	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, &out)
	}
	if changes := plannedSetupChanges(t, out.String()); len(changes) != 1 || changes[0] != offer {
		t.Fatalf("planned changes %q, want only the offer %q", changes, offer)
	}
	if !hasLine(out.String(), "not applied: "+offer) || hasLine(out.String(), "applied: "+offer) {
		t.Errorf("the offer write failure was not reported as not applied:\n%s", &out)
	}
	assertNoModeAfterResult(t, out.String())
	if state, _ := dispatch.Onboarding(path, "o/r"); state != "" {
		t.Errorf("onboarding recorded %q although its write failed", state)
	}

	out.Reset()
	h.start = func(string) error { return nil }
	if code := h.setup(setupPROnlyArgs); code != 0 || !hasLine(out.String(), "applied: "+offer) {
		t.Fatalf("rerun: exit %d, want 0 with %q applied\n%s", code, offer, &out)
	}
	lines := strings.Split(out.String(), "\n")
	last := lines[len(lines)-2]
	if !strings.HasPrefix(last, "mode:") {
		t.Errorf("a successful run ends with a mode: line, got %q", last)
	}
	if state, _ := dispatch.Onboarding(path, "o/r"); state != "configured" {
		t.Errorf("onboarding = %q after the rerun, want configured", state)
	}
}

func TestSetupInterruptedRepoLeavesAnotherReposEntryByteIdentical(t *testing.T) {
	other := `{"session":"work","repo":"other/legacy","future": [1,  2.50],"dir":"/other","mode":"pr-only"}`
	path := writeSetupConfig(t, `{"dispatch":{"repos":[`+other+`]}}`)
	before := compactRepoEntry(t, path, "other/legacy")
	var out bytes.Buffer
	h := setupFixture(path, &out)
	h.start = func(string) error { return errors.New("tmux unavailable") }

	code := h.setup(setupPROnlyArgs)

	if code != 1 || !hasLine(out.String(), "not applied: start session and daemon") {
		t.Fatalf("exit %d, want 1 with the session start not applied\n%s", code, &out)
	}
	if got := compactRepoEntry(t, path, "o/r"); !strings.Contains(got, `"mode":"pr-only"`) {
		t.Errorf("repo A's choices were not committed: %s", got)
	}
	if after := compactRepoEntry(t, path, "other/legacy"); after != before {
		t.Errorf("another repo's entry changed:\nbefore %s\nafter  %s", before, after)
	}
}

func TestSetupRepairsSessionlessEnrollmentChangingOnlyTheSession(t *testing.T) {
	path := writeSetupConfig(t, `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","mode":"pr-only","agent":"claude","concurrencyCap":1,"future":[1,  2.50],"note":"keep"}]}}`)
	before := compactRepoEntry(t, path, "o/r")
	var out bytes.Buffer
	h := setupFixture(path, &out)

	if code := h.setup(setupPROnlyArgs); code != 0 {
		t.Fatalf("exit %d, want 0\n%s", code, &out)
	}

	var was, now map[string]json.RawMessage
	if err := json.Unmarshal([]byte(before), &was); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(compactRepoEntry(t, path, "o/r")), &now); err != nil {
		t.Fatal(err)
	}
	if want := `"` + up.SessionName + `"`; string(now["session"]) != want {
		t.Errorf("session = %s, want %s", now["session"], want)
	}
	if len(now) != len(was)+1 {
		t.Errorf("entry has %d keys, want the original %d plus session: %v", len(now), len(was), now)
	}
	for key, value := range was {
		if string(now[key]) != string(value) {
			t.Errorf("key %q changed: %s -> %s", key, value, now[key])
		}
	}

	repaired, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := h.setup(setupPROnlyArgs); code != 0 || !hasLine(out.String(), "no changes") {
		t.Fatalf("second identical run: exit %d, want 0 with `no changes`\n%s", code, &out)
	}
	if again, _ := os.ReadFile(path); !bytes.Equal(again, repaired) {
		t.Error("the second identical run changed the config bytes")
	}
}

func TestSetupRefusesNonGitHubCheckoutsAndLeavesTheUserConfigAbsent(t *testing.T) {
	notGitHub := t.TempDir()
	if out, err := exec.Command("git", "init", notGitHub).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", notGitHub, "remote", "add", "origin", "https://gitlab.example.com/o/r.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v %s", err, out)
	}
	for name, dir := range map[string]string{"outside a git checkout": t.TempDir(), "origin is not GitHub": notGitHub} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			path := filepath.Join(t.TempDir(), "config.json")
			h := setupFixture(path, &stdout)
			h.stderr = &stderr
			h.identity = func() (dispatch.RepoIdentity, error) { return dispatch.SetupIdentity(dir) }

			code := h.setup(setupPROnlyArgs)

			if code != 1 || !strings.Contains(stderr.String(), "not a GitHub checkout") {
				t.Errorf("exit %d, stderr %q; want 1 and `not a GitHub checkout`", code, &stderr)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("user config exists after the refusal (stat: %v)", err)
			}
			if strings.Contains(stdout.String(), "Preview") {
				t.Errorf("a refused checkout reached the Preview:\n%s", &stdout)
			}
		})
	}
}

// The decisions the shared defaults give `autonomy setup` (#1809): the prompt
// defaults of a fresh repo, a legacy alias (an entry with no mode) and an
// explicit denial applied with --yes.
func TestSetupDefaultDecisions(t *testing.T) {
	const (
		prOnly = `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"work","mode":"pr-only","agent":"claude","concurrencyCap":2}]}}`
		legacy = `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"work"}]}}`
	)
	for name, tc := range map[string]struct {
		before, input string
		args          []string
		wantMode      string // empty: the config stays as it was
		wantSession   string
		wantCap       int
		wantOut       []string
	}{
		"fresh repo accepts every default": {
			before: `{}`, input: "\n\n\n\n\ny\n",
			wantMode: setupdefaults.DefaultPromptMode, wantSession: setupdefaults.DefaultSession, wantCap: setupdefaults.DefaultHostCapacity,
			wantOut: []string{
				"Mode (off / pr-only / eligible-automerge) [off]: ",
				"Client (claude / codex) [claude]: ",
				"Planning client (claude / codex / inherit) [inherit]: ",
				"Implementation client (claude / codex / inherit) [inherit]: ",
			},
		},
		"legacy entry offers off and the default client": {
			before: legacy, input: "\n\n\n\n\nn\n",
			wantOut: []string{"local mode: legacy", "agent: claude", "Mode (off / pr-only / eligible-automerge) [off]: "},
		},
		"explicit off is applied without starting a session": {
			before: prOnly, args: []string{"--yes", "--mode", "off", "--agent", "claude", "--capacity", "2"},
			wantMode: setupdefaults.ModeOff, wantSession: "work", wantCap: 2,
			wantOut: []string{"local mode: pr-only"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			path := writeSetupConfig(t, tc.before)
			h := setupFixture(path, &out)
			h.input = strings.NewReader(tc.input)
			starts := 0
			h.start = func(string) error { starts++; return nil }

			if code := h.setup(tc.args); code != 0 {
				t.Fatalf("exit %d:\n%s", code, &out)
			}
			for _, want := range tc.wantOut {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output lacks %q:\n%s", want, &out)
				}
			}
			if starts != 0 {
				t.Errorf("session start ran %d times for mode %q", starts, tc.wantMode)
			}
			if tc.wantMode == "" {
				if got, _ := os.ReadFile(path); string(got) != tc.before {
					t.Fatalf("config changed: %s", got)
				}
				return
			}
			cfg, err := dispatch.LoadConfig(path)
			if err != nil || len(cfg.Repos) != 1 {
				t.Fatalf("config: %+v %v", cfg, err)
			}
			entry := cfg.Repos[0]
			if string(entry.Mode) != strconv.Quote(tc.wantMode) || string(entry.Agent) != strconv.Quote(setupdefaults.DefaultAgent) ||
				entry.PlanAgent != nil || entry.ImplementAgent != nil ||
				entry.Session != tc.wantSession || entry.ConcurrencyCap == nil || *entry.ConcurrencyCap != tc.wantCap {
				t.Fatalf("recorded entry %+v, want mode %q agent %q no stage keys session %q cap %d",
					entry, tc.wantMode, setupdefaults.DefaultAgent, tc.wantSession, tc.wantCap)
			}
		})
	}
}

// `--yes` still needs `--mode` when the repo records no valid mode, whatever
// other flags come with it, including the stage flags that otherwise let it
// through. A valid recorded mode keeps the stage-flags-only argv working.
func TestSetupYesWithoutModeExitsTwoWhenNoValidModeRecorded(t *testing.T) {
	entry := func(mode string) string {
		return `{"dispatch":{"repos":[{"repo":"o/r","dir":"/work","session":"work"` + mode + `}]}}`
	}
	for name, tc := range map[string]struct {
		before string
		args   []string
		want   int
	}{
		"unenrolled":                            {`{}`, []string{"--yes"}, 2},
		"unenrolled with stage flags":           {`{}`, []string{"--yes", "--plan-agent", "codex"}, 2},
		"legacy entry with no mode":             {entry(``), []string{"--yes"}, 2},
		"legacy entry with stage flags":         {entry(``), []string{"--yes", "--plan-agent", "codex"}, 2},
		"invalid recorded mode":                 {entry(`,"mode":"bogus"`), []string{"--yes"}, 2},
		"invalid recorded mode with stage flag": {entry(`,"mode":"bogus"`), []string{"--yes", "--plan-agent", "codex"}, 2},
		"valid recorded mode with stage flags":  {entry(`,"mode":"pr-only"`), []string{"--yes", "--plan-agent", "codex"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			path := writeSetupConfig(t, tc.before)
			h := setupFixture(path, &out)

			code := h.setup(tc.args)

			if code != tc.want {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.want, &out)
			}
			got, _ := os.ReadFile(path)
			if tc.want == 0 {
				if string(got) == tc.before {
					t.Error("the allowed argv changed nothing")
				}
				return
			}
			if !strings.Contains(out.String(), "--mode") {
				t.Errorf("the refusal does not name --mode:\n%s", &out)
			}
			if string(got) != tc.before {
				t.Errorf("config bytes changed: %s", got)
			}
		})
	}
}
