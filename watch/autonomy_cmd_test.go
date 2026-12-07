package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/readiness"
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
