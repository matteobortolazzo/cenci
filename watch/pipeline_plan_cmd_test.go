package main_test

// Black-box CLI integration tests for `cenci pipeline plan-check <id>`
// (ticket #560): flag/usage-exit surface, JSON shape (decision/plan added
// alongside the existing {state, next_actions, artifacts, warnings, errors}
// contract), and the exit-code framing that deliberately diverges from
// every other mechanics verb's blanket "err != nil -> exit 1" -- decision
// "none"/"multiple" exit 0 despite a non-nil internal Go error and a
// populated errors[]; only decision "" (ErrPlanMalformed) exits 1. Runs the
// real built `cenci` binary as a subprocess (binaryPath, built once in
// TestMain in main_test.go), reusing pipeline_cmd_test.go's own
// pipelineEnv/writeFakeGh helpers since this file lives in the same
// `package main_test` (its own initGitRepoWithCommitForCLITest below is a
// local helper, not a reuse of pipeline_cmd_test.go's commit-less
// initGitRepoForCLITest -- these tests need an initial commit for
// gitHeadShaForCLITest's `git rev-parse HEAD` to resolve).

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
)

// planCheckContract mirrors the JSON contract's field names exactly,
// intentionally NOT importing internal/pipeline's own Output type so this
// black-box test only cares about the wire format.
type planCheckContract struct {
	State       string   `json:"state"`
	NextActions []string `json:"next_actions"`
	Artifacts   []string `json:"artifacts"`
	Warnings    []string `json:"warnings"`
	Errors      []string `json:"errors"`
	Decision    string   `json:"decision"`
	// DraftFreshness (#853) is populated only alongside an "awaiting-input"
	// decision -- omitted (zero value) for every other decision, per
	// pipeline.Output's `omitempty` json tag.
	DraftFreshness string `json:"draft_freshness"`
	Plan           *struct {
		Mode                string `json:"mode"`
		Slug                string `json:"slug"`
		TicketID            int    `json:"ticketId"`
		IsChild             bool   `json:"isChild"`
		IsLastChild         bool   `json:"isLastChild"`
		ParentID            int    `json:"parentId"`
		EscalationNonce     string `json:"escalationNonce"`
		EscalationCommentID int64  `json:"escalationCommentId"`
	} `json:"plan"`
}

// writeFakeGhTicketView writes a fake `gh` covering only `gh issue view <id>
// --json state,updatedAt [...]`, responding with the given state/updatedAt.
func writeFakeGhTicketView(t *testing.T, dir, state, updatedAt string) {
	t.Helper()
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"issue\" ] && [ \"$2\" = \"view\" ]; then echo '{\"state\":\"" + state + "\",\"updatedAt\":\"" + updatedAt + "\"}'; exit 0; fi\n" +
		"echo \"unexpected gh invocation: $*\" 1>&2\n" +
		"exit 1\n"
	exectest.WriteExecutable(t, filepath.Join(dir, "gh"), body)
}

func gitCommitPlanFile(t *testing.T, repoRoot, id, slug, sha, createdAt string) {
	t.Helper()
	gitCommitPlanFileWithStatus(t, repoRoot, id, slug, sha, createdAt, "planned")
}

// gitCommitPlanFileWithStatus is gitCommitPlanFile's underlying writer, with
// the front-matter `status` value exposed so the awaiting-input decision
// test (#826) can override it away from the default "planned".
func gitCommitPlanFileWithStatus(t *testing.T, repoRoot, id, slug, sha, createdAt, status string) {
	t.Helper()
	dir := filepath.Join(repoRoot, ".plans")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .plans: %v", err)
	}
	content := "---\n" +
		"version: 1\n" +
		"mode: ticket\n" +
		"ticketId: " + id + "\n" +
		"ticketTitle: \"Some ticket\"\n" +
		"slug: " + slug + "\n" +
		"isChild: false\n" +
		"isLastChild: false\n" +
		"parentId: null\n" +
		"createdAt: " + createdAt + "\n" +
		"status: " + status + "\n" +
		"planCommitSha: " + sha + "\n" +
		"stalenessPaths: watch\n" +
		"---\n" +
		"## Ticket Details\nsome ticket details\n\n" +
		"## Implementation Plan\ndo the thing\n\n" +
		"## Architectural Context\nsome architectural context\n"
	path := filepath.Join(dir, id+"-"+slug+".md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write plan file: %v", err)
	}
}

// gitCommitPlanFileAwaitingInputWithEscalation is gitCommitPlanFileWithStatus's
// awaiting-input variant extended with escalationNonce/escalationCommentId
// (#849): a distinct helper rather than widening gitCommitPlanFileWithStatus's
// signature, so every existing call site stays untouched. nonce/commentID
// empty means "omit the key" (the absent-anchor case).
func gitCommitPlanFileAwaitingInputWithEscalation(t *testing.T, repoRoot, id, slug, sha, createdAt, nonce, commentID string) {
	t.Helper()
	dir := filepath.Join(repoRoot, ".plans")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .plans: %v", err)
	}
	content := "---\n" +
		"version: 1\n" +
		"mode: ticket\n" +
		"ticketId: " + id + "\n" +
		"ticketTitle: \"Some ticket\"\n" +
		"slug: " + slug + "\n" +
		"isChild: false\n" +
		"isLastChild: false\n" +
		"parentId: null\n" +
		"createdAt: " + createdAt + "\n" +
		"status: awaiting-input\n" +
		"planCommitSha: " + sha + "\n" +
		"stalenessPaths: watch\n"
	if nonce != "" {
		content += "escalationNonce: " + nonce + "\n"
	}
	if commentID != "" {
		content += "escalationCommentId: " + commentID + "\n"
	}
	content += "---\n" +
		"## Ticket Details\nsome ticket details\n\n" +
		"## Implementation Plan\ndo the thing\n\n" +
		"## Architectural Context\nsome architectural context\n"
	path := filepath.Join(dir, id+"-"+slug+".md")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write plan file: %v", err)
	}
}

func gitHeadShaForCLITest(t *testing.T, repoRoot string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", repoRoot, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func initGitRepoWithCommitForCLITest(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("commit", "--allow-empty", "-q", "-m", "init")
}

// -- usage/exit-2 -----------------------------------------------------------

func TestPipelinePlanCheck_MissingID_Exit2(t *testing.T) {
	cmd := exec.Command(binaryPath, "pipeline", "plan-check")
	output, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("exit code = %d, want 2\n%s", exitErr.ExitCode(), output)
	}
	if !strings.Contains(string(output), "cenci pipeline plan-check: usage:") {
		t.Errorf("output = %q, want it to contain the plan-check usage marker", output)
	}
	if strings.TrimSpace(string(output)) == "" {
		t.Fatal("expected non-empty usage output")
	}
}

func TestPipelinePlanCheck_UnknownFlag_Exit2(t *testing.T) {
	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--bogus")
	output, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("exit code = %d, want 2\n%s", exitErr.ExitCode(), output)
	}
}

// -- decision "none": no plan file yet, exit 0 despite a populated errors[] -

func TestPipelinePlanCheck_NoPlanFile_DecisionNoneExit0(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check with no plan file: want exit 0, got error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "none" {
		t.Errorf("decision = %q, want none", c.Decision)
	}
	if len(c.Errors) == 0 {
		t.Error("errors = [], want a populated errors[] naming the missing plan file (still exit 0 -- 'none' is a normal continuation branch, not a hard-stop domain error)")
	}
	if c.NextActions == nil || c.Artifacts == nil || c.Warnings == nil {
		t.Error("next_actions/artifacts/warnings must stay non-nil arrays")
	}
}

// -- leftover core.worktree (#2073): errors[] says how to remove the key ----

// Run from inside the repository: --repo would skip the root lookup.
func TestPipelinePlanCheck_LeftoverCoreWorktree_NamesTheUnsetCommand(t *testing.T) {
	repoDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	initGitRepoWithCommitForCLITest(t, repoDir)
	runGit(t, repoDir, "worktree", "add", "-q", filepath.Join(t.TempDir(), "linked"))
	config := filepath.Join(repoDir, ".git", "config")
	runGit(t, "/", "config", "--file", config, "core.worktree", filepath.Join(t.TempDir(), "gone", "worktree"))

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "1")
	cmd.Dir = repoDir
	output, err := cmd.Output()

	if err == nil {
		t.Fatalf("plan-check: want a non-zero exit\n%s", output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	got := strings.Join(c.Errors, "\n")
	for _, want := range []string{"fatal: ", "core.worktree", "git -C / config --file '" + config + "' --unset core.worktree"} {
		if !strings.Contains(got, want) {
			t.Errorf("errors = %q, want it to contain %q", got, want)
		}
	}
}

// -- decision "multiple": ambiguous, exit 0, both paths in artifacts[] -----

func TestPipelinePlanCheck_TwoMatches_DecisionMultipleExit0(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	sha := gitHeadShaForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", sha, "2026-07-20T20:00:00Z")
	gitCommitPlanFile(t, repoDir, "42", "add-thing-v2", sha, "2026-07-20T20:00:00Z")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check with two plan files: want exit 0, got error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "multiple" {
		t.Errorf("decision = %q, want multiple", c.Decision)
	}
	if len(c.Artifacts) != 2 {
		t.Errorf("artifacts = %v, want both matched plan paths", c.Artifacts)
	}
	if len(c.Errors) == 0 {
		t.Error("errors = [], want a populated errors[] naming the ambiguous match (still exit 0)")
	}
}

// -- decision "resume": happy path, fresh plan, exit 0, plan metadata echoed

func TestPipelinePlanCheck_ValidFreshPlan_DecisionResumeExit0(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGhTicketView(t, fakeDir, "OPEN", "2026-07-20T19:00:00Z")
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	sha := gitHeadShaForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", sha, "2026-07-20T20:00:00Z")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir, "--repo-slug", "o/r")
	cmd.Env = pipelineEnv(fakeDir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check valid fresh plan: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "resume" {
		t.Errorf("decision = %q, want resume", c.Decision)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on a clean resume", c.Errors)
	}
	if c.Plan == nil {
		t.Fatal("plan metadata must be echoed on a resume decision")
	}
	if c.Plan.Slug != "add-thing" || c.Plan.TicketID != 42 {
		t.Errorf("plan metadata = %+v, want slug=add-thing ticketId=42", c.Plan)
	}
}

// -- --replan-requested short-circuits to "replan", exit 0 -----------------

func TestPipelinePlanCheck_ReplanRequested_DecisionReplanExit0(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", "deadbeef", "2026-07-20T20:00:00Z")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir, "--replan-requested")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check --replan-requested: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "replan" {
		t.Errorf("decision = %q, want replan", c.Decision)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on replan", c.Errors)
	}
}

func TestPipelinePlanCheck_DispatchReplanRequiresCurrentRelease(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGhTicketView(t, fakeDir, "OPEN", "2026-07-20T21:00:00Z")
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", gitHeadShaForCLITest(t, repoDir), "2026-07-20T20:00:00Z")
	path := filepath.Join(repoDir, ".plans", "42-add-thing.md")
	plan, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(plan))
	record := func(kind, sha string) string {
		return fmt.Sprintf(`{"kind":%q,"planSha256":%q,"recordedAt":"2026-07-20T20:01:00Z"}`, kind, sha)
	}
	for _, tt := range []struct {
		name, authorization, stage, extra, refusal string
		fresh                                      bool
	}{
		{name: "matches", authorization: record("lean", digest), stage: "waiting_for_plan_approval"},
		{name: "not stale", authorization: record("lean", digest), stage: "waiting_for_plan_approval", fresh: true, refusal: "dispatched replan requires a stale plan"},
		{name: "held", authorization: record("held", digest), stage: "waiting_for_plan_approval", refusal: "awaiting human plan review"},
		{name: "modified", authorization: record("lean", strings.Repeat("0", 64)), stage: "waiting_for_plan_approval", refusal: "plan changed since approval"},
		{name: "unrecorded", stage: "waiting_for_plan_approval", refusal: "plan authorization unrecorded"},
		{name: "unreadable record", authorization: `{"kind":"typo"}`, stage: "waiting_for_plan_approval", refusal: "plan authorization unreadable"},
		{name: "execution started", authorization: record("lean", digest), stage: "executed", refusal: "not in a pre-execution stage"},
		{name: "leftover worktree", authorization: record("lean", digest), stage: "waiting_for_plan_approval", extra: `,"worktreePath":"/leftover"`, refusal: "worktree or PR is already recorded"},
		{name: "unreadable state", refusal: "could not read pipeline state"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			statePath := filepath.Join(dir, "42.json")
			state := "{"
			if tt.stage != "" {
				fields := tt.extra
				if tt.authorization != "" {
					fields += `,"authorization":` + tt.authorization
				}
				state = fmt.Sprintf(`{"schemaVersion":2,"id":"42","stage":%q%s}`, tt.stage, fields)
			}
			if err := os.WriteFile(statePath, []byte(state), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir, "--repo-slug", "o/r", "--state-dir", dir, "--dispatch-replan")
			cmd.Env = pipelineEnv(fakeDir)
			if tt.fresh {
				freshGh := t.TempDir()
				writeFakeGhTicketView(t, freshGh, "OPEN", "2026-07-20T19:00:00Z")
				cmd.Env = pipelineEnv(freshGh)
			}
			out, err := cmd.Output()
			var c planCheckContract
			if jerr := json.Unmarshal(out, &c); jerr != nil {
				t.Fatalf("plan-check: %v, output %q (JSON: %v)", err, out, jerr)
			}
			if tt.refusal == "" {
				if err != nil || c.Decision != "stale" || len(c.Errors) != 0 || len(c.Artifacts) != 1 || c.Artifacts[0] != path {
					t.Fatalf("authorized stale plan: %v, %+v", err, c)
				}
			} else {
				ee, ok := err.(*exec.ExitError)
				if !ok || ee.ExitCode() != 1 || c.Decision != "" || !strings.Contains(strings.Join(c.Errors, " "), tt.refusal) {
					t.Fatalf("expected refusal %q: %v, %+v", tt.refusal, err, c)
				}
			}
			if after, err := os.ReadFile(statePath); err != nil || string(after) != state {
				t.Fatalf("plan-check must not modify state: %v, %s", err, after)
			}
		})
	}
}

// -- decision "awaiting-input" (#826): exit 0, no errors[], zero gh calls --

// TestPipelinePlanCheck_AwaitingInputStatus_DecisionExit0 covers the new
// plan-check decision at the CLI surface: no fake `gh` on PATH at all --
// a real gh invocation would fail the subprocess outright, proving the
// awaiting-input short-circuit never reaches the freshness check.
func TestPipelinePlanCheck_AwaitingInputStatus_DecisionExit0(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFileWithStatus(t, repoDir, "42", "add-thing", "deadbeef", "2026-07-20T20:00:00Z", "awaiting-input")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir()) // no gh on PATH at all
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check awaiting-input: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "awaiting-input" {
		t.Errorf("decision = %q, want awaiting-input", c.Decision)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on an awaiting-input decision", c.Errors)
	}
	if c.Plan == nil {
		t.Fatal("plan metadata must be echoed on an awaiting-input decision")
	}
	if c.Plan.Slug != "add-thing" || c.Plan.TicketID != 42 {
		t.Errorf("plan metadata = %+v, want slug=add-thing ticketId=42", c.Plan)
	}
}

// -- draft_freshness field (#853): git-only staleness check on the
// awaiting-input decision, echoed alongside the existing plan fields. Real
// git is left reachable on PATH (no gh needed either -- this branch pays for
// no gh round-trip). Decision stays "awaiting-input" and exit code stays 0
// in every case.

// commitFileForCLITest adds one commit touching relPath under repoRoot, the
// CLI-test-package twin of planfile_test.go's gitCommitFile (this file lives
// in `package main_test`, not `package pipeline`, so it needs its own copy).
func commitFileForCLITest(t *testing.T, repoRoot, relPath, content string) {
	t.Helper()
	full := filepath.Join(repoRoot, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(full), err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", relPath, err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoRoot}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("add", relPath)
	run("commit", "-q", "-m", "update "+relPath)
}

func TestPipelinePlanCheck_AwaitingInputStatus_DraftFreshness_StalenessPathTouched_Stale(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	sha := gitHeadShaForCLITest(t, repoDir)
	gitCommitPlanFileWithStatus(t, repoDir, "42", "add-thing", sha, "2026-07-20T20:00:00Z", "awaiting-input")
	// gitCommitPlanFileWithStatus's stalenessPaths is "watch" -- touch it.
	commitFileForCLITest(t, repoDir, "watch/main.go", "watch change")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check awaiting-input, stale draft: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "awaiting-input" {
		t.Errorf("decision = %q, want awaiting-input (draft freshness must never change the decision)", c.Decision)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none", c.Errors)
	}
	if c.DraftFreshness != "stale" {
		t.Errorf("draft_freshness = %q, want stale", c.DraftFreshness)
	}
}

func TestPipelinePlanCheck_AwaitingInputStatus_DraftFreshness_UnrelatedCommit_Fresh(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	sha := gitHeadShaForCLITest(t, repoDir)
	gitCommitPlanFileWithStatus(t, repoDir, "42", "add-thing", sha, "2026-07-20T20:00:00Z", "awaiting-input")
	// gitCommitPlanFileWithStatus's stalenessPaths is "watch" -- this commit
	// touches an unrelated path.
	commitFileForCLITest(t, repoDir, "docs/unrelated.md", "unrelated change")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check awaiting-input, fresh draft: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "awaiting-input" {
		t.Errorf("decision = %q, want awaiting-input", c.Decision)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none", c.Errors)
	}
	if c.DraftFreshness != "fresh" {
		t.Errorf("draft_freshness = %q, want fresh (an unrelated-path commit outside stalenessPaths)", c.DraftFreshness)
	}
}

func TestPipelinePlanCheck_AwaitingInputStatus_DraftFreshness_UnreachableOrEmptySha_Unknown(t *testing.T) {
	const baseWarning = "draft freshness unknown: planCommitSha is empty, malformed, or unreachable in git -- treated as stale"
	cases := []struct {
		name string
		sha  string
		// wantErrDetail distinguishes the two "unknown" causes reachable
		// here (review fix): "unreachable sha" is a valid-looking 40-hex
		// value that fails planfile.CommitsBehind's `git rev-list --count`
		// call (a genuine CommitsBehind failure, the same class
		// planIsStale/dispatch.go already propagate in full) -- its
		// warning must carry that underlying error text appended to
		// baseWarning. "empty sha" short-circuits inside draftFreshness
		// before ever calling CommitsBehind, so it has no underlying error
		// to append and keeps baseWarning's exact existing wording.
		wantErrDetail bool
	}{
		{"unreachable sha", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", true},
		{"empty sha", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repoDir := t.TempDir()
			initGitRepoWithCommitForCLITest(t, repoDir)
			gitCommitPlanFileWithStatus(t, repoDir, "42", "add-thing", tc.sha, "2026-07-20T20:00:00Z", "awaiting-input")

			cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
			output, err := cmd.Output()
			if err != nil {
				t.Fatalf("plan-check awaiting-input, %s: unexpected error: %v\n%s", tc.name, err, output)
			}
			var c planCheckContract
			if jerr := json.Unmarshal(output, &c); jerr != nil {
				t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
			}
			if c.Decision != "awaiting-input" {
				t.Errorf("decision = %q, want awaiting-input (an unverifiable planCommitSha must not change the decision or fail the command)", c.Decision)
			}
			if len(c.Errors) != 0 {
				t.Errorf("errors = %v, want none", c.Errors)
			}
			if c.DraftFreshness != "unknown" {
				t.Errorf("draft_freshness = %q, want unknown (%s is an unverifiable freshness baseline)", c.DraftFreshness, tc.name)
			}
			if len(c.Warnings) != 1 {
				t.Fatalf("warnings = %v, want exactly one entry", c.Warnings)
			}
			warning := c.Warnings[0]
			if tc.wantErrDetail {
				if warning == baseWarning || !strings.HasPrefix(warning, baseWarning) || !strings.Contains(warning, "commits-behind check failed:") {
					t.Errorf("warning = %q, want baseWarning plus an appended commits-behind failure detail (%s must surface its underlying git error, not collapse to the bare unknown message)", warning, tc.name)
				}
			} else if warning != baseWarning {
				t.Errorf("warning = %q, want exactly %q (%s never reaches CommitsBehind, so it has no underlying error to append)", warning, baseWarning, tc.name)
			}
		})
	}
}

// -- escalation anchor echo (#849): plan.escalationNonce/escalationCommentId
// alongside the awaiting-input decision, at the CLI JSON surface. CheckPlan
// echoes whatever the front matter carries verbatim (unvalidated), so both
// present and absent front-matter values surface here without changing the
// decision or exit code.

// TestPipelinePlanCheck_AwaitingInputStatus_EscalationAnchorEchoed_PresentValid
// covers AC5's "present" case at the CLI boundary: no fake `gh` on PATH at
// all, proving the awaiting-input short-circuit never reaches the freshness
// check even with the new fields set.
func TestPipelinePlanCheck_AwaitingInputStatus_EscalationAnchorEchoed_PresentValid(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFileAwaitingInputWithEscalation(t, repoDir, "42", "add-thing", "deadbeef", "2026-07-20T20:00:00Z",
		"0123456789abcdef0123456789abcdef", "123456789")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir()) // no gh on PATH at all
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check awaiting-input with escalation anchor: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "awaiting-input" {
		t.Errorf("decision = %q, want awaiting-input", c.Decision)
	}
	if c.Plan == nil {
		t.Fatal("plan metadata must be echoed on an awaiting-input decision")
	}
	if c.Plan.EscalationNonce != "0123456789abcdef0123456789abcdef" {
		t.Errorf("plan.escalationNonce = %q, want the front-matter nonce echoed verbatim", c.Plan.EscalationNonce)
	}
	if c.Plan.EscalationCommentID != 123456789 {
		t.Errorf("plan.escalationCommentId = %d, want 123456789", c.Plan.EscalationCommentID)
	}
}

// TestPipelinePlanCheck_AwaitingInputStatus_EscalationAnchorAbsent_ZeroValuesUnaffectedDecision
// is a non-regression confirmation (AC5's "absent fields echo zero values
// without changing the decision or the exit code"): it is expected to PASS
// already today, since json.Unmarshal leaves the contract's new fields at
// their zero value when the plan's escalationNonce/escalationCommentId keys
// are absent -- there is no new logic gap exposed by this specific case.
func TestPipelinePlanCheck_AwaitingInputStatus_EscalationAnchorAbsent_ZeroValuesUnaffectedDecision(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFileWithStatus(t, repoDir, "42", "add-thing", "deadbeef", "2026-07-20T20:00:00Z", "awaiting-input")

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("plan-check awaiting-input without escalation anchor: unexpected error: %v\n%s", err, output)
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "awaiting-input" {
		t.Errorf("decision = %q, want awaiting-input (absent anchor fields must not change the decision)", c.Decision)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none (absent anchor fields must not fail the exit code)", c.Errors)
	}
	if c.Plan == nil {
		t.Fatal("plan metadata must be echoed")
	}
	if c.Plan.EscalationNonce != "" {
		t.Errorf("plan.escalationNonce = %q, want empty (absent from front matter)", c.Plan.EscalationNonce)
	}
	if c.Plan.EscalationCommentID != 0 {
		t.Errorf("plan.escalationCommentId = %d, want 0 (absent from front matter)", c.Plan.EscalationCommentID)
	}
}

// -- malformed plan: the one genuine domain error, exit 1 -------------------

func TestPipelinePlanCheck_MalformedPlan_Exit1(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	dir := filepath.Join(repoDir, ".plans")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .plans: %v", err)
	}
	// Missing front matter entirely.
	content := "## Ticket Details\nx\n## Implementation Plan\nx\n## Architectural Context\nx\n"
	if err := os.WriteFile(filepath.Join(dir, "42-add-thing.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write plan file: %v", err)
	}

	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir)
	output, err := cmd.Output()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("malformed plan: expected *exec.ExitError, got %T: %v\n%s", err, err, output)
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("malformed plan: exit = %d, want 1 (the one genuine domain error)", exitErr.ExitCode())
	}
	var c planCheckContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	if c.Decision != "" {
		t.Errorf("decision = %q, want unset on a malformed plan", c.Decision)
	}
	if len(c.Errors) == 0 {
		t.Error("errors = [], want a populated errors[] naming the front-matter failure")
	}
}

// -- `pipeline` object (#1293): the persisted pipeline state echoed next to
// the decision. The per-decision byte-identity of everything else is pinned
// by pipeline_plan_cmd_golden_test.go.

// planCheckPipelineContract decodes only what these tests assert on.
type planCheckPipelineContract struct {
	Decision string   `json:"decision"`
	Warnings []string `json:"warnings"`
	Pipeline *struct {
		Stage              string `json:"stage"`
		WorktreePath       string `json:"worktreePath"`
		Branch             string `json:"branch"`
		WorktreeRegistered bool   `json:"worktreeRegistered"`
	} `json:"pipeline"`
}

// runPlanCheckReplan runs `plan-check 42 --replan-requested` (no gh needed)
// and returns the raw stdout, the decoded contract and the exit code.
func runPlanCheckReplan(t *testing.T, repoDir, stateDir string, env []string) (string, planCheckPipelineContract, int) {
	t.Helper()
	cmd := exec.Command(binaryPath, "pipeline", "plan-check", "42", "--repo", repoDir, "--state-dir", stateDir, "--replan-requested")
	if env != nil {
		cmd.Env = env
	}
	output, err := cmd.Output()
	exit := 0
	if err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("plan-check: unexpected non-ExitError: %v", err)
		}
		exit = exitErr.ExitCode()
	}
	var c planCheckPipelineContract
	if jerr := json.Unmarshal(output, &c); jerr != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", jerr, output)
	}
	return string(output), c, exit
}

func TestPipelinePlanCheck_NoStateFile_PipelineObjectIsExactlyNewAndUnregistered(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", gitHeadShaForCLITest(t, repoDir), "2026-07-20T20:00:00Z")

	raw, _, exit := runPlanCheckReplan(t, repoDir, t.TempDir(), nil)
	if exit != 0 {
		t.Fatalf("exit = %d, want 0", exit)
	}
	const want = `"pipeline":{"stage":"new","worktreeRegistered":false}}` + "\n"
	if !strings.HasSuffix(raw, want) {
		t.Errorf("output = %s, want it to end with the exact object %s", raw, want)
	}
}

func TestPipelinePlanCheck_RegisteredWorktree_EchoesRecordedStateAsRegistered(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", gitHeadShaForCLITest(t, repoDir), "2026-07-20T20:00:00Z")
	stateDir := t.TempDir()
	if out, err := exec.Command(binaryPath, "pipeline", "worktree", "42", "--slug", "add-thing", "--repo", repoDir, "--state-dir", stateDir).CombinedOutput(); err != nil {
		t.Fatalf("pipeline worktree (setup): %v\n%s", err, out)
	}

	_, c, exit := runPlanCheckReplan(t, repoDir, stateDir, nil)
	if exit != 0 {
		t.Fatalf("exit = %d, want 0", exit)
	}
	if c.Pipeline == nil {
		t.Fatal("pipeline object missing")
	}
	wantDir := filepath.Join(repoDir, ".worktrees", "42-add-thing")
	if !c.Pipeline.WorktreeRegistered || c.Pipeline.WorktreePath != wantDir || c.Pipeline.Branch != "feature/42-add-thing" || c.Pipeline.Stage != "new" {
		t.Errorf("pipeline = %+v, want the recorded worktree %s on feature/42-add-thing, registered", *c.Pipeline, wantDir)
	}
}

// TestPipelinePlanCheck_GitWorktreeListFails_UnregisteredWithOneWarningDecisionAndExitUnchanged
// is AC3: a PATH shim `git` fails only `worktree list`.
func TestPipelinePlanCheck_GitWorktreeListFails_UnregisteredWithOneWarningDecisionAndExitUnchanged(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", gitHeadShaForCLITest(t, repoDir), "2026-07-20T20:00:00Z")
	stateDir := t.TempDir()
	state := `{"schemaVersion":2,"id":"42","stage":"executed","worktreePath":"` + filepath.Join(repoDir, ".worktrees", "42-add-thing") +
		`","branch":"feature/42-add-thing","updatedAt":"2024-01-01T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(stateDir, "42.json"), []byte(state), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}
	shimDir := t.TempDir()
	writeGitShim(t, shimDir, filepath.Join(t.TempDir(), "git.log"), "worktree list")

	_, c, exit := runPlanCheckReplan(t, repoDir, stateDir, pipelineEnv(shimDir))
	if exit != 0 {
		t.Errorf("exit = %d, want 0 (a git failure never changes the exit code)", exit)
	}
	if c.Decision != "replan" {
		t.Errorf("decision = %q, want replan (a git failure never changes the decision)", c.Decision)
	}
	if c.Pipeline == nil || c.Pipeline.WorktreeRegistered {
		t.Errorf("pipeline = %+v, want worktreeRegistered false", c.Pipeline)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "git worktree list --porcelain") {
		t.Errorf("warnings = %v, want exactly one entry naming the git failure", c.Warnings)
	}
}

// TestPipelinePlanCheck_FinalizedState_EmitsPrUrlAndPrNumberJSONKeys pins the
// wire key names (`prUrl`, `prNumber`) the implement skill reads, and that
// they are omitted when the state records no PR.
func TestPipelinePlanCheck_FinalizedState_EmitsPrUrlAndPrNumberJSONKeys(t *testing.T) {
	pipelineObject := func(t *testing.T, stateJSON string) map[string]any {
		t.Helper()
		repoDir := t.TempDir()
		initGitRepoWithCommitForCLITest(t, repoDir)
		gitCommitPlanFile(t, repoDir, "42", "add-thing", gitHeadShaForCLITest(t, repoDir), "2026-07-20T20:00:00Z")
		stateDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(stateDir, "42.json"), []byte(stateJSON), 0o644); err != nil {
			t.Fatalf("write state: %v", err)
		}
		raw, _, exit := runPlanCheckReplan(t, repoDir, stateDir, nil)
		if exit != 0 {
			t.Fatalf("exit = %d, want 0", exit)
		}
		var top struct {
			Pipeline map[string]any `json:"pipeline"`
		}
		if err := json.Unmarshal([]byte(raw), &top); err != nil {
			t.Fatalf("stdout is not valid JSON: %v\n%s", err, raw)
		}
		return top.Pipeline
	}

	t.Run("with a PR", func(t *testing.T) {
		p := pipelineObject(t, `{"schemaVersion":2,"id":"42","stage":"finalized","prUrl":"https://github.com/o/r/pull/7","prNumber":7}`)
		if p["stage"] != "finalized" {
			t.Errorf("pipeline.stage = %v, want finalized", p["stage"])
		}
		if p["prUrl"] != "https://github.com/o/r/pull/7" {
			t.Errorf("pipeline.prUrl = %v, want the seeded URL", p["prUrl"])
		}
		if p["prNumber"] != float64(7) {
			t.Errorf("pipeline.prNumber = %v, want 7", p["prNumber"])
		}
	})

	t.Run("without a PR the keys are omitted", func(t *testing.T) {
		p := pipelineObject(t, `{"schemaVersion":2,"id":"42","stage":"finalized"}`)
		for _, key := range []string{"prUrl", "prNumber"} {
			if _, present := p[key]; present {
				t.Errorf("pipeline carries %q = %v, want it omitted when empty/zero", key, p[key])
			}
		}
	})
}

func TestPipelinePlanCheck_UnknownPersistedStage_EchoedWithDecisionUnchanged(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoWithCommitForCLITest(t, repoDir)
	gitCommitPlanFile(t, repoDir, "42", "add-thing", gitHeadShaForCLITest(t, repoDir), "2026-07-20T20:00:00Z")
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(stateDir, "42.json"), []byte(`{"schemaVersion":2,"id":"42","stage":"quantum"}`), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}

	_, c, exit := runPlanCheckReplan(t, repoDir, stateDir, nil)
	if exit != 0 {
		t.Errorf("exit = %d, want 0", exit)
	}
	if c.Decision != "replan" {
		t.Errorf("decision = %q, want replan", c.Decision)
	}
	if c.Pipeline == nil || c.Pipeline.Stage != "quantum" {
		t.Errorf("pipeline = %+v, want the unknown stage %q echoed", c.Pipeline, "quantum")
	}
}
