package main_test

// Black-box CLI integration tests for `cenci pipeline <stage> <id>` (ticket
// #558): the structured {state, next_actions, artifacts, warnings, errors}
// contract for all five stages, --approve, and exit codes 0/1/2 per
// docs/cli-conventions.md (domain errors: full contract on stdout + exit 1;
// malformed CLI: one-line stderr hint + exit 2). Runs the real built
// `cenci` binary as a subprocess (binaryPath, built once in TestMain in
// main_test.go), matching close_test.go's own convention, with a fake `gh`
// on PATH (exectest helpers) standing in for the one real op wired in this
// ticket (prepare's `gh issue view <id>`, Q&A #2).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/exectest"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
)

// pipelineContract mirrors the JSON contract's field names exactly
// (docs/cli-conventions.md + the plan's Structured Output Contract),
// intentionally NOT importing internal/pipeline's own Output type so this
// black-box test only cares about the wire format, not an internal Go type.
type pipelineContract struct {
	State       string   `json:"state"`
	NextActions []string `json:"next_actions"`
	Artifacts   []string `json:"artifacts"`
	Warnings    []string `json:"warnings"`
	Errors      []string `json:"errors"`
	Decision    string   `json:"decision"`
}

// writeFakeGh writes a fake `gh` to dir. When invoked as `gh issue view
// <id> ...`, it exits 0 with a minimal valid issue JSON if notFound is
// false, or exits 1 with gh's real "could not resolve" GraphQL error text
// if notFound is true (the ticket-not-found domain-error path).
func writeFakeGh(t *testing.T, dir string, notFound bool) {
	t.Helper()
	var body string
	if notFound {
		body = "#!/bin/sh\n" +
			"echo 'GraphQL: Could not resolve to an Issue with the number of 424242. (repository.issue)' 1>&2\n" +
			"exit 1\n"
	} else {
		body = "#!/bin/sh\n" +
			"echo '{\"number\":42,\"title\":\"Change\",\"state\":\"OPEN\"}'\n" +
			"exit 0\n"
	}
	exectest.WriteExecutable(t, filepath.Join(dir, "gh"), body)
}

// pipelineEnv returns a subprocess environment with fakeDir prepended to
// the inherited PATH so a fake `gh` resolves first, while everything else
// (git, sh, coreutils) still resolves normally off the real system PATH.
//
// The three launch variables are stripped from the inherited environment: a
// cenci-launched dev sandbox sets CENCI_LAUNCH_ID ambiently, and `pipeline
// label --transition working` records whatever launch it finds (#1292), so an
// ambient value would silently change what every working-transition test
// writes. A test that wants a launch sets it explicitly on top of this.
//
// The attended posture is stripped for the same reason (#1464): the sandbox
// also sets CENCI_ATTENDED=0 ambiently, and `plan --approve` now reads it, so
// the baseline here is a human at the keyboard. A test that wants the
// unattended posture passes it through pipelineEnvWith. An autonomous `plan
// --authorization` queries planning.attended when the variable is absent
// (#1846), so a test leaving it absent there isolates XDG_CONFIG_HOME.
func pipelineEnv(fakeDir string) []string {
	return pipelineEnvWith(fakeDir)
}

// pipelineEnvWith is pipelineEnv plus extra KEY=VALUE entries. An empty
// fakeDir leaves PATH as inherited.
func pipelineEnvWith(fakeDir string, extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CENCI_LAUNCH_ID=") || strings.HasPrefix(kv, "CENCI_SANDBOX_CONTAINER=") || strings.HasPrefix(kv, "CENCI_SANDBOX_RUNTIME=") ||
			strings.HasPrefix(kv, pipeline.AttendedEnv+"=") || strings.HasPrefix(kv, pipeline.AttendedOriginEnv+"=") {
			continue
		}
		env = append(env, kv)
	}
	if fakeDir != "" {
		env = append(env, "PATH="+fakeDir+":"+os.Getenv("PATH"))
	}
	return append(env, extra...)
}

func runPipelineCLI(t *testing.T, fakeDir string, args ...string) (pipelineContract, []byte, *exec.ExitError) {
	t.Helper()
	return runPipelineCLIWith(t, fakeDir, nil, args...)
}

// runPipelineCLIWith is runPipelineCLI with extra KEY=VALUE environment entries.
func runPipelineCLIWith(t *testing.T, fakeDir string, extraEnv []string, args ...string) (pipelineContract, []byte, *exec.ExitError) {
	t.Helper()
	cmd := exec.Command(binaryPath, append([]string{"pipeline"}, args...)...)
	cmd.Env = pipelineEnvWith(fakeDir, extraEnv...)
	output, err := cmd.Output()
	var exitErr *exec.ExitError
	if err != nil {
		var ok bool
		exitErr, ok = err.(*exec.ExitError)
		if !ok {
			t.Fatalf("pipeline %v: unexpected non-ExitError: %v", args, err)
		}
	}
	var contract pipelineContract
	if len(output) > 0 {
		if jerr := json.Unmarshal(output, &contract); jerr != nil {
			t.Fatalf("pipeline %v: stdout is not valid JSON: %v\n%s", args, jerr, output)
		}
	}
	return contract, output, exitErr
}

func assertArraysNonNil(t *testing.T, stage string, c pipelineContract) {
	t.Helper()
	if c.NextActions == nil {
		t.Errorf("%s: next_actions = nil, want non-nil (possibly empty) array", stage)
	}
	if c.Artifacts == nil {
		t.Errorf("%s: artifacts = nil, want non-nil (possibly empty) array", stage)
	}
	if c.Warnings == nil {
		t.Errorf("%s: warnings = nil, want non-nil (possibly empty) array", stage)
	}
	if c.Errors == nil {
		t.Errorf("%s: errors = nil, want non-nil (possibly empty) array", stage)
	}
}

// -- structured output contract, exit 0 path -----------------------------

// TestPipelinePrepare_ContractAllArraysPresentExit0 covers AC1/AC2 for the
// first stage: prepare succeeds (fake gh confirms the ticket exists),
// exits 0, and the JSON contract's four arrays are always present.
func TestPipelinePrepare_ContractAllArraysPresentExit0(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()

	c, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("pipeline prepare: unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "prepared" {
		t.Errorf("state = %q, want %q", c.State, "prepared")
	}
	assertArraysNonNil(t, "prepare", c)
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on success", c.Errors)
	}
}

// TestPipelinePrepare_Idempotent_ReprepareSucceeds covers the plan's
// assumption that prepare is idempotent: running it twice for the same
// ticket must not error the second time. Ticket #636: the second run is now
// a monotonic no-op specifically -- exit 0 (asserted via exitErr == nil,
// i.e. process exit code 0) with the no-op warning surfaced in the JSON
// contract's warnings[], not just a bare "no error" outcome.
func TestPipelinePrepare_Idempotent_ReprepareSucceeds(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()

	if _, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "42", "--state-dir", stateDir); exitErr != nil {
		t.Fatalf("first prepare: unexpected exit %d", exitErr.ExitCode())
	}
	c, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("second prepare: unexpected exit %d, want idempotent success (exit 0)", exitErr.ExitCode())
	}
	if c.State != "prepared" {
		t.Errorf("state = %q, want %q (idempotent re-run)", c.State, "prepared")
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on idempotent re-prepare", c.Errors)
	}
	if len(c.Warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one no-op warning on the idempotent re-prepare", c.Warnings)
	}
	wantWarning := `already at stage "prepared"; prepare is a no-op`
	if c.Warnings[0] != wantWarning {
		t.Errorf("warnings[0] = %q, want %q", c.Warnings[0], wantWarning)
	}
}

// TestPipelineFullValidSequence_AllFiveStagesExit0 drives prepare -> plan ->
// plan --approve -> execute -> review -> finalize end to end against the
// same ticket id and state dir, asserting the contract's `state` field
// advances exactly as the plan's state table describes, with all five
// stages tested (AC1).
func TestPipelineFullValidSequence_AllFiveStagesExit0(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()
	planRepo := planRepoForCLITest(t)

	steps := []struct {
		args      []string
		wantState string
	}{
		{[]string{"prepare", "42"}, "prepared"},
		{[]string{"plan", "42"}, "waiting_for_plan_approval"},
		{[]string{"plan", "42", "--approve"}, "plan_approved"},
		{[]string{"execute", "42"}, "executed"},
		{[]string{"review", "42"}, "reviewed"},
		{[]string{"finalize", "42"}, "finalized"},
	}
	for _, step := range steps {
		args := append(append([]string{}, step.args...), "--state-dir", stateDir, "--repo", planRepo)
		c, _, exitErr := runPipelineCLI(t, fakeDir, args...)
		if exitErr != nil {
			t.Fatalf("%v: unexpected exit %d", step.args, exitErr.ExitCode())
		}
		if c.State != step.wantState {
			t.Fatalf("%v: state = %q, want %q", step.args, c.State, step.wantState)
		}
		assertArraysNonNil(t, strings.Join(step.args, " "), c)
		if len(c.Errors) != 0 {
			t.Errorf("%v: errors = %v, want none", step.args, c.Errors)
		}
	}
}

// -- await-input (#826): new stage command, dual-predecessor bare `plan` --

// TestPipelineAwaitInput_FromPrepared_ContractExit0 covers await-input's own
// forward transition at the CLI surface.
func TestPipelineAwaitInput_FromPrepared_ContractExit0(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()

	if _, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "42", "--state-dir", stateDir); exitErr != nil {
		t.Fatalf("prepare: unexpected exit %d", exitErr.ExitCode())
	}
	c, _, exitErr := runPipelineCLI(t, fakeDir, "await-input", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("await-input: unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "waiting_for_input" {
		t.Errorf("state = %q, want %q", c.State, "waiting_for_input")
	}
	assertArraysNonNil(t, "await-input", c)
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on success", c.Errors)
	}
}

// TestPipelineAwaitInput_BeforePrepared_Exit1WithErrors covers await-input's
// "too early" sentinel: reuses ErrNotPrepared, same failure class as bare
// `plan` (the plan's Assumptions).
func TestPipelineAwaitInput_BeforePrepared_Exit1WithErrors(t *testing.T) {
	fakeDir := t.TempDir()
	stateDir := t.TempDir()

	c, _, exitErr := runPipelineCLI(t, fakeDir, "await-input", "42", "--state-dir", stateDir)
	if exitErr == nil {
		t.Fatal("await-input before prepare: want a non-zero exit, got 0")
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("await-input before prepare: exit = %d, want 1 (domain error)", exitErr.ExitCode())
	}
	if len(c.Errors) == 0 {
		t.Error("await-input before prepare: errors = [], want at least one populated error")
	}
}

// TestPipelineAwaitInput_ApproveFlag_Exit2 covers the CLI-grammar guard:
// --approve is meaningful only for `plan`, so using it on await-input is a
// usage error (exit 2), like every other non-plan stage.
func TestPipelineAwaitInput_ApproveFlag_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline", "await-input", "42", "--approve")
}

// TestPipelineBarePlan_FromWaitingForInput_ResumesToWaitingForPlanApproval
// drives the full escalation-resume sequence at the CLI surface: prepare ->
// await-input -> bare plan must land at waiting_for_plan_approval, exactly
// like the never-escalated prepare -> plan path -- the dual-predecessor rule
// end to end, not just the in-package transition() unit test.
func TestPipelineBarePlan_FromWaitingForInput_ResumesToWaitingForPlanApproval(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()

	for _, step := range [][]string{{"prepare", "42"}, {"await-input", "42"}} {
		args := append(append([]string{}, step...), "--state-dir", stateDir)
		if _, _, exitErr := runPipelineCLI(t, fakeDir, args...); exitErr != nil {
			t.Fatalf("%v: unexpected exit %d", step, exitErr.ExitCode())
		}
	}

	c, _, exitErr := runPipelineCLI(t, fakeDir, "plan", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("plan (resume from waiting_for_input): unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "waiting_for_plan_approval" {
		t.Errorf("state = %q, want %q", c.State, "waiting_for_plan_approval")
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on the resume path", c.Errors)
	}
}

// TestPipelineAwaitInput_ReEscalation_MonotonicNoOp covers the epic's
// "re-escalation is a monotonic no-op" requirement at the CLI surface: once
// bare `plan` has already advanced a ticket to waiting_for_plan_approval,
// calling await-input again must not rewind it and must surface the #636
// no-op warning.
func TestPipelineAwaitInput_ReEscalation_MonotonicNoOp(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()

	for _, step := range [][]string{{"prepare", "42"}, {"await-input", "42"}, {"plan", "42"}} {
		args := append(append([]string{}, step...), "--state-dir", stateDir)
		if _, _, exitErr := runPipelineCLI(t, fakeDir, args...); exitErr != nil {
			t.Fatalf("%v: unexpected exit %d", step, exitErr.ExitCode())
		}
	}

	c, _, exitErr := runPipelineCLI(t, fakeDir, "await-input", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("re-escalation: unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "waiting_for_plan_approval" {
		t.Errorf("state = %q, want unchanged %q (re-escalation must never rewind)", c.State, "waiting_for_plan_approval")
	}
	if len(c.Warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one no-op warning", c.Warnings)
	}
	wantWarning := `already at stage "waiting_for_plan_approval"; await-input is a no-op`
	if c.Warnings[0] != wantWarning {
		t.Errorf("warnings[0] = %q, want %q", c.Warnings[0], wantWarning)
	}
}

// -- domain errors: exit 1, full contract with errors[] -------------------

// TestPipelineExecute_BeforePlanApproved_Exit1WithErrors is the AC's key
// guard, exercised at the CLI surface: execute must not be reachable
// before plan_approved, and the failure must be a domain error (full JSON
// contract on stdout, errors[] populated, exit 1) — not a malformed-CLI
// exit 2.
func TestPipelineExecute_BeforePlanApproved_Exit1WithErrors(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()

	if _, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "42", "--state-dir", stateDir); exitErr != nil {
		t.Fatalf("prepare: unexpected exit %d", exitErr.ExitCode())
	}
	if _, _, exitErr := runPipelineCLI(t, fakeDir, "plan", "42", "--state-dir", stateDir); exitErr != nil {
		t.Fatalf("plan: unexpected exit %d", exitErr.ExitCode())
	}

	c, _, exitErr := runPipelineCLI(t, fakeDir, "execute", "42", "--state-dir", stateDir)
	if exitErr == nil {
		t.Fatal("execute before plan_approved: want a non-zero exit, got 0")
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("execute before plan_approved: exit = %d, want 1 (domain error)", exitErr.ExitCode())
	}
	assertArraysNonNil(t, "execute (blocked)", c)
	if len(c.Errors) == 0 {
		t.Error("execute before plan_approved: errors = [], want at least one populated error")
	}
	if c.State != "waiting_for_plan_approval" {
		t.Errorf("execute before plan_approved: state = %q, want unchanged %q", c.State, "waiting_for_plan_approval")
	}
}

// TestPipelinePlan_BeforePrepare_Exit1WithErrors covers "plan before
// prepare" from the plan's state table.
func TestPipelinePlan_BeforePrepare_Exit1WithErrors(t *testing.T) {
	fakeDir := t.TempDir()
	stateDir := t.TempDir()

	c, _, exitErr := runPipelineCLI(t, fakeDir, "plan", "42", "--state-dir", stateDir)
	if exitErr == nil {
		t.Fatal("plan before prepare: want a non-zero exit, got 0")
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("plan before prepare: exit = %d, want 1 (domain error)", exitErr.ExitCode())
	}
	assertArraysNonNil(t, "plan (blocked)", c)
	if len(c.Errors) == 0 {
		t.Error("plan before prepare: errors = [], want at least one populated error")
	}
}

// TestPipelineReview_BeforeExecute_Exit1WithErrors and
// TestPipelineFinalize_BeforeReview_Exit1WithErrors cover the remaining two
// "Invalid-from example (tested)" rows of the plan's state table.

func TestPipelineReview_BeforeExecute_Exit1WithErrors(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()
	planRepo := planRepoForCLITest(t)

	for _, step := range [][]string{{"prepare", "42"}, {"plan", "42"}, {"plan", "42", "--approve"}} {
		args := append(append([]string{}, step...), "--state-dir", stateDir, "--repo", planRepo)
		if _, _, exitErr := runPipelineCLI(t, fakeDir, args...); exitErr != nil {
			t.Fatalf("%v: unexpected exit %d", step, exitErr.ExitCode())
		}
	}

	c, _, exitErr := runPipelineCLI(t, fakeDir, "review", "42", "--state-dir", stateDir)
	if exitErr == nil || exitErr.ExitCode() != 1 {
		t.Fatalf("review before execute: exit = %v, want 1 (domain error)", exitErr)
	}
	if len(c.Errors) == 0 {
		t.Error("review before execute: errors = [], want at least one populated error")
	}
}

func TestPipelineFinalize_BeforeReview_Exit1WithErrors(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()
	planRepo := planRepoForCLITest(t)

	for _, step := range [][]string{{"prepare", "42"}, {"plan", "42"}, {"plan", "42", "--approve"}, {"execute", "42"}} {
		args := append(append([]string{}, step...), "--state-dir", stateDir, "--repo", planRepo)
		if _, _, exitErr := runPipelineCLI(t, fakeDir, args...); exitErr != nil {
			t.Fatalf("%v: unexpected exit %d", step, exitErr.ExitCode())
		}
	}

	c, _, exitErr := runPipelineCLI(t, fakeDir, "finalize", "42", "--state-dir", stateDir)
	if exitErr == nil || exitErr.ExitCode() != 1 {
		t.Fatalf("finalize before review: exit = %v, want 1 (domain error)", exitErr)
	}
	if len(c.Errors) == 0 {
		t.Error("finalize before review: errors = [], want at least one populated error")
	}
}

// TestPipelinePrepare_TicketNotFound_Exit1WithErrors covers the state
// table's "ticket-not-found -> errors[], exit 1" row: gh confirms the
// ticket does not exist, which must be a domain error, not a crash or a
// malformed-CLI exit 2.
func TestPipelinePrepare_TicketNotFound_Exit1WithErrors(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, true)
	stateDir := t.TempDir()

	c, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "424242", "--state-dir", stateDir)
	if exitErr == nil {
		t.Fatal("prepare with unknown ticket: want a non-zero exit, got 0")
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("prepare with unknown ticket: exit = %d, want 1 (domain error)", exitErr.ExitCode())
	}
	assertArraysNonNil(t, "prepare (ticket not found)", c)
	if len(c.Errors) == 0 {
		t.Error("prepare with unknown ticket: errors = [], want at least one populated error")
	}
	if c.State != "new" {
		t.Errorf("prepare with unknown ticket: state = %q, want unchanged %q (prepare never completed)", c.State, "new")
	}
}

// -- malformed CLI: exit 2, one-line stderr hint, no stdout JSON ---------
//
// usageMarker is the expected prefix of pipeline_cmd.go's own one-line
// usage hint (mirroring close_cmd.go's "cenci close: usage: ..." and
// babysit_cmd.go's "cenci babysit: usage: ..." pattern). Asserting on it
// (not just the exit code) matters: without it, every case below would
// coincidentally exit 2 today already via main.go's *generic*
// "unknown subcommand \"pipeline\"" fallback (since "pipeline" isn't a
// registered verb yet) even before pipeline_cmd.go exists — a false green
// that would prove nothing about pipeline's own flag parsing.
const usageMarker = "cenci pipeline: usage:"

func assertPipelineUsageExit2(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command(binaryPath, args...)
	output, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("%v: expected *exec.ExitError, got %T: %v\n%s", args, err, err, output)
	}
	if exitErr.ExitCode() != 2 {
		t.Errorf("%v: exit code = %d, want 2\n%s", args, exitErr.ExitCode(), output)
	}
	if !strings.Contains(string(output), usageMarker) {
		t.Errorf("%v: output = %q, want it to contain pipeline's own usage hint %q (not the generic unknown-subcommand fallback)", args, output, usageMarker)
	}
}

func TestPipeline_MissingID_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline", "prepare")
}

func TestPipeline_NonNumericID_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline", "prepare", "abc")
}

func TestPipeline_UnknownStage_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline", "frobnicate", "42")
}

func TestPipeline_MissingStage_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline")
}

func TestPipeline_TrailingUnexpectedArg_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline", "prepare", "42", "unexpected")
}

// TestPipeline_ApproveOnNonPlanStage_Exit2 covers the CLI-grammar guard on
// --approve: it is meaningful only for `plan` (Q&A #1). Using it on any
// other stage is an unrecognized/conflicting flag for that stage, which
// docs/cli-conventions.md treats as a usage error (exit 2), not a domain
// error.
func TestPipeline_ApproveOnNonPlanStage_Exit2(t *testing.T) {
	assertPipelineUsageExit2(t, "pipeline", "execute", "42", "--approve")
}

// TestPipeline_MalformedCLI_ErrorsGoToStderrNotStdout locks in
// docs/cli-conventions.md's split: usage errors print a one-line hint to
// stderr and must never emit the stdout JSON contract (that's reserved for
// domain errors).
func TestPipeline_MalformedCLI_ErrorsGoToStderrNotStdout(t *testing.T) {
	cmd := exec.Command(binaryPath, "pipeline", "prepare", "abc")
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	_ = cmd.Run()

	if strings.TrimSpace(stdout.String()) != "" {
		t.Errorf("stdout = %q, want empty for a malformed-CLI usage error", stdout.String())
	}
	if !strings.Contains(stderr.String(), usageMarker) {
		t.Errorf("stderr = %q, want it to contain pipeline's own usage hint %q", stderr.String(), usageMarker)
	}
}

// -- state persisted at .cenci/pipeline/<id>.json (AC3), via --repo -------

// TestPipeline_StateFilePersistedAtCanonicalRepoPath proves the AC's exact
// on-disk location by using --repo (not --state-dir) to point at a real
// temp git repo, letting the command compute the canonical
// <repo>/.cenci/pipeline/<id>.json path itself.
func TestPipeline_StateFilePersistedAtCanonicalRepoPath(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	repoDir := t.TempDir()
	initGitRepoForCLITest(t, repoDir)

	if _, _, exitErr := runPipelineCLI(t, fakeDir, "prepare", "42", "--repo", repoDir); exitErr != nil {
		t.Fatalf("prepare --repo: unexpected exit %d", exitErr.ExitCode())
	}

	wantPath := filepath.Join(repoDir, ".cenci", "pipeline", "42.json")
	raw, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("expected state file at %s: %v", wantPath, err)
	}
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("state file at %s is not valid JSON: %v\n%s", wantPath, err, raw)
	}
	if _, ok := probe["schemaVersion"]; !ok {
		t.Errorf("state file missing schemaVersion field: %s", raw)
	}
}

func initGitRepoForCLITest(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v\n%s", dir, err, out)
	}
}

// -- `cenci pipeline reset <id>` (#732) --------------------------------------

// TestPipelineReset_AfterFinalize_ContractShowsNewStateAndStageWarning drives
// prepare through finalize, then resets: state returns to "new", next_actions
// is non-empty (StageNew's guidance), artifacts is empty (the file is gone),
// no errors, and a warning names the stage it was reset from.
func TestPipelineReset_AfterFinalize_ContractShowsNewStateAndStageWarning(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()
	planRepo := planRepoForCLITest(t)

	for _, step := range [][]string{
		{"prepare", "42"}, {"plan", "42"}, {"plan", "42", "--approve"},
		{"execute", "42"}, {"review", "42"}, {"finalize", "42"},
	} {
		args := append(append([]string{}, step...), "--state-dir", stateDir, "--repo", planRepo)
		if _, _, exitErr := runPipelineCLI(t, fakeDir, args...); exitErr != nil {
			t.Fatalf("%v: unexpected exit %d", step, exitErr.ExitCode())
		}
	}

	c, _, exitErr := runPipelineCLI(t, fakeDir, "reset", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("pipeline reset: unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "new" {
		t.Errorf("state = %q, want %q", c.State, "new")
	}
	if len(c.NextActions) == 0 {
		t.Error("next_actions = [], want the StageNew guidance")
	}
	if len(c.Artifacts) != 0 {
		t.Errorf("artifacts = %v, want empty (the file is gone)", c.Artifacts)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none", c.Errors)
	}
	foundStageWarning := false
	for _, w := range c.Warnings {
		if strings.Contains(w, `from stage "finalized"`) {
			foundStageWarning = true
		}
	}
	if !foundStageWarning {
		t.Errorf("warnings = %v, want one naming the reset stage %q", c.Warnings, "finalized")
	}
}

// TestPipelineReset_NoStateFile_IdempotentWarningExit0 covers the missing-
// state-file idempotent case.
func TestPipelineReset_NoStateFile_IdempotentWarningExit0(t *testing.T) {
	stateDir := t.TempDir()

	c, _, exitErr := runPipelineCLI(t, "", "reset", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("pipeline reset (no state): unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "new" {
		t.Errorf("state = %q, want %q", c.State, "new")
	}
	if len(c.Warnings) != 1 || c.Warnings[0] != "no pipeline state for 42; nothing to reset" {
		t.Errorf("warnings = %v, want the idempotent no-op warning", c.Warnings)
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none", c.Errors)
	}
}

// TestPipelineReset_CorruptFile_DecodeWarningExit0FileGone covers the
// corrupt-state-file recovery path.
func TestPipelineReset_CorruptFile_DecodeWarningExit0FileGone(t *testing.T) {
	stateDir := t.TempDir()
	path := filepath.Join(stateDir, "42.json")
	if err := os.WriteFile(path, []byte("{not valid json"), 0o644); err != nil {
		t.Fatal(err)
	}

	c, _, exitErr := runPipelineCLI(t, "", "reset", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("pipeline reset (corrupt): unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "new" {
		t.Errorf("state = %q, want %q", c.State, "new")
	}
	found := false
	for _, w := range c.Warnings {
		if strings.Contains(w, "could not be decoded") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want a decode-failure warning", c.Warnings)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("corrupt state file %s still exists, want it deleted", path)
	}
}

// TestPipelineReset_DeleteFails_Exit1WithErrorsPopulated covers the delete-
// failure domain-error path: full contract on stdout, errors[] populated,
// exit 1.
func TestPipelineReset_DeleteFails_Exit1WithErrorsPopulated(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses Unix directory permission checks; cannot simulate a delete failure")
	}
	stateDir := t.TempDir()
	path := filepath.Join(stateDir, "42.json")
	seedPipelineState(t, path, "42", "finalized")
	if err := os.WriteFile(path+".lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o755) })

	c, output, exitErr := runPipelineCLI(t, "", "reset", "42", "--state-dir", stateDir)
	if exitErr == nil {
		t.Fatal("pipeline reset with an undeletable state dir: want a non-zero exit, got 0")
	}
	if exitErr.ExitCode() != 1 {
		t.Errorf("exit = %d, want 1 (domain error)", exitErr.ExitCode())
	}
	if len(output) == 0 {
		t.Fatal("stdout is empty, want the full JSON contract even on a delete failure")
	}
	if len(c.Errors) == 0 {
		t.Error("errors = [], want the delete error populated")
	}
	if c.State != "finalized" {
		t.Errorf("state = %q, want %q (the stage still on disk)", c.State, "finalized")
	}
}

// -- malformed CLI: exit 2, reset's own usage hint, no stdout JSON ----------

func TestPipelineReset_MissingID_Exit2(t *testing.T) {
	assertPipelineVerbUsageExit2(t, "cenci pipeline reset: usage:", "pipeline", "reset")
}

func TestPipelineReset_NonNumericID_Exit2(t *testing.T) {
	assertPipelineVerbUsageExit2(t, "cenci pipeline reset: usage:", "pipeline", "reset", "abc")
}

func TestPipelineReset_UnknownFlag_Exit2(t *testing.T) {
	assertPipelineVerbUsageExit2(t, "cenci pipeline reset: usage:", "pipeline", "reset", "42", "--bogus-flag")
}

func TestPipelineReset_TrailingPositional_Exit2(t *testing.T) {
	assertPipelineVerbUsageExit2(t, "cenci pipeline reset: usage:", "pipeline", "reset", "42", "unexpected")
}

// -- #588: empty arrays marshal as [], never null ----------------------------

// TestPipelineReset_NeverEmitsNullInJSON guards the stable JSON contract on
// reset's own output specifically (the idempotent no-op path, whose
// artifacts[] is always empty).
func TestPipelineReset_NeverEmitsNullInJSON(t *testing.T) {
	stateDir := t.TempDir()

	_, output, exitErr := runPipelineCLI(t, "", "reset", "42", "--state-dir", stateDir)
	if exitErr != nil {
		t.Fatalf("pipeline reset: unexpected exit %d", exitErr.ExitCode())
	}
	if strings.Contains(string(output), ":null") {
		t.Errorf("reset JSON contains \":null\": %s (#588: empty arrays must marshal as [], never null)", output)
	}
}

// -- ticket #688: plan-file-triggered stage adoption (closing #718 item 1) --

// writePlanFileForCLITest writes a minimal, validly-shaped
// `.plans/<id>-<slug>.md` under repoDir (all three sections adoptPlanFileStage's
// reused parseAndValidatePlan requires, plus a matching slug/ticketId). This
// file lives in package main_test, a separate package from
// internal/pipeline's own test fixtures (adopt_test.go's writePlanFile), so
// it cannot reuse those package-internal helpers directly.
func writePlanFileForCLITest(t *testing.T, repoDir, id, slug string) string {
	t.Helper()
	dir := filepath.Join(repoDir, ".plans")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir .plans: %v", err)
	}
	path := filepath.Join(dir, id+"-"+slug+".md")
	content := "---\n" +
		"slug: " + slug + "\n" +
		"ticketId: " + id + "\n" +
		"---\n" +
		"\n## Ticket Details\nsome details\n\n" +
		"## Implementation Plan\ndo things\n\n" +
		"## Architectural Context\nsome context\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write plan file: %v", err)
	}
	return path
}

// TestPipelinePlanApprove_AdoptsPreStageTrackingPlan_Exit0WithWarning is the
// plan's case-13 CLI-level E2E: a ticket with a valid `.plans/<id>-*.md`
// file on disk but NO prior pipeline state file at all (the literal #718
// repro -- stage tracking predates or was deleted for this ticket) must
// still succeed on `plan --approve` via the real binary, landing at
// plan_approved with the adoption warning surfaced in warnings[]. Uses
// --repo (not --state-dir) so plan discovery and the canonical state path
// both resolve under the same real temp git repo, exactly like
// TestPipeline_StateFilePersistedAtCanonicalRepoPath above. No fake `gh` is
// installed: adoption is offline (adopt_test.go's own case 12 pins that the
// `command` seam is never invoked), so a real ambient PATH suffices.
func TestPipelinePlanApprove_AdoptsPreStageTrackingPlan_Exit0WithWarning(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoForCLITest(t, repoDir)
	writePlanFileForCLITest(t, repoDir, "42", "add-thing")

	c, _, exitErr := runPipelineCLI(t, "", "plan", "42", "--approve", "--repo", repoDir)
	if exitErr != nil {
		t.Fatalf("plan --approve (adoption): unexpected exit %d", exitErr.ExitCode())
	}
	if c.State != "plan_approved" {
		t.Errorf("state = %q, want %q", c.State, "plan_approved")
	}
	if len(c.Errors) != 0 {
		t.Errorf("errors = %v, want none on a successful adoption", c.Errors)
	}
	found := false
	for _, w := range c.Warnings {
		if strings.Contains(w, "adopted plan file") {
			found = true
		}
	}
	if !found {
		t.Errorf("warnings = %v, want an adoption warning", c.Warnings)
	}
}

// -- plan authorization (#1464) -----------------------------------------------

const (
	unattendedEnv = pipeline.AttendedEnv + "=0"
	attendedEnv   = pipeline.AttendedEnv + "=1"
)

// planRepoForCLITest returns a directory holding one valid plan for ticket 42,
// for the `--repo` flag: plan --approve now resolves the plan to bind or check
// its authorization record.
func planRepoForCLITest(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writePlanFileForCLITest(t, dir, "42", "add-thing")
	return dir
}

func cliPlanHash(t *testing.T, repoDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoDir, ".plans", "42-add-thing.md"))
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// cliAuthorization returns the decoded authorization field of ticket 42's
// state file, or nil when it carries none.
func cliAuthorization(t *testing.T, stateDir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stateDir, "42.json"))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var s struct {
		Authorization map[string]any `json:"authorization"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return s.Authorization
}

// cliStep runs one CLI step against the shared state dir and plan repo and
// fails the test on a non-zero exit.
func cliStep(t *testing.T, fakeDir string, env []string, stateDir, planRepo string, args ...string) pipelineContract {
	t.Helper()
	full := append(append([]string{}, args...), "--state-dir", stateDir, "--repo", planRepo)
	c, _, exitErr := runPipelineCLIWith(t, fakeDir, env, full...)
	if exitErr != nil {
		t.Fatalf("%v: unexpected exit %d (errors %v)", args, exitErr.ExitCode(), c.Errors)
	}
	return c
}

func TestPipelineAuthorization_UsageErrors_Exit2AndNothingIsWritten(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"human is writable only by dispatch approve or an attended launch", []string{"plan", "42", "--authorization", "human"}},
		{"unknown kind", []string{"plan", "42", "--authorization", "bogus"}},
		{"empty kind", []string{"plan", "42", "--authorization", ""}},
		{"missing value", []string{"plan", "42", "--authorization"}},
		{"together with --approve", []string{"plan", "42", "--approve", "--authorization", "lean"}},
		{"on prepare", []string{"prepare", "42", "--authorization", "lean"}},
		{"on await-input", []string{"await-input", "42", "--authorization", "lean"}},
		{"on execute", []string{"execute", "42", "--authorization", "lean"}},
		{"on review", []string{"review", "42", "--authorization", "lean"}},
		{"on finalize", []string{"finalize", "42", "--authorization", "lean"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			args := append(append([]string{"pipeline"}, tc.args...), "--state-dir", stateDir, "--repo", planRepoForCLITest(t))
			cmd := exec.Command(binaryPath, args...)
			cmd.Env = pipelineEnvWith("")
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != 2 {
				t.Fatalf("exit = %v, want 2", err)
			}
			if !strings.Contains(stderr.String(), usageMarker) {
				t.Errorf("stderr = %q, want pipeline's usage hint", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty for a usage error", stdout.String())
			}
			if entries, _ := os.ReadDir(stateDir); len(entries) != 0 {
				t.Errorf("state dir holds %d entries after a usage error, want none", len(entries))
			}
		})
	}
}

func TestPipelineAuthorization_UsageLineNamesTheFlag(t *testing.T) {
	cmd := exec.Command(binaryPath, "pipeline")
	cmd.Env = pipelineEnvWith("")
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "--authorization") {
		t.Errorf("usage = %q, want it to name --authorization", out)
	}
}

// -- computed eligibility verdict (#1846) -------------------------------------

// tipPlanBody is eligible under every rule set.
const tipPlanBody = "## Ticket Details\nTicket body.\n## Implementation Plan\n### Summary\nShort.\n" +
	"### Files to Modify\n- `watch/internal/foo.go` — change\n### Files to Create\n- `docs/readme.md` — new\n" +
	"### Implementation Order\n1. Do it.\n### Size Check\nVerdict: within\n### Size Estimate: S\nBound: 10 files\n" +
	"### Split Recommendation\nNone.\n### Risks\n- none\n### Open Questions\nNone.\n## Architectural Context\nPatterns.\n"

var sensitivePlanBody = strings.Replace(tipPlanBody, "watch/internal/foo.go", "src/auth/login.go", 1)

// tipRepo is ticket 42's plan repo as the policy read needs it: a clone of a
// file:// origin named o/r whose main tip commits a lean config, a fake `gh`
// that logs every call, and an isolated XDG_CONFIG_HOME.
type tipRepo struct{ repo, fakeDir, stateDir, configHome string }

func newTipRepo(t *testing.T) tipRepo {
	t.Helper()
	// Not t.TempDir: its test-name characters do not belong in a file:// URL.
	root, err := os.MkdirTemp("", "cenci-tip")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	r := tipRepo{repo: filepath.Join(root, "clone"), fakeDir: t.TempDir(), stateDir: t.TempDir(), configHome: t.TempDir()}
	bare := filepath.Join(root, "o", "r.git")
	runGit(t, root, "init", "-q", "--bare", "-b", "main", bare)
	runGit(t, root, "clone", "-q", "file://"+bare, r.repo)
	r.commitConfig(t, `{"planning":{"autonomy":"lean"}}`)
	exectest.WriteExecutable(t, filepath.Join(r.fakeDir, "gh"), "#!/bin/sh\necho \"$*\" >> \"$0.log\"\n"+
		"case \"$1 $2\" in\n'api repos/o/r') echo '{\"default_branch\":\"main\"}' ;;\n"+
		"'issue view') echo '{\"number\":42,\"title\":\"Change\",\"state\":\"OPEN\"}' ;;\n*) exit 1 ;;\nesac\n")
	r.writePlan(t, "42-add-thing.md", "status: planned", tipPlanBody)
	return r
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commitConfig commits config as .cenci/config.json and pushes it, so the next
// policy read sees it on the tip.
func (r tipRepo) commitConfig(t *testing.T, config string) {
	t.Helper()
	writeTestFile(t, filepath.Join(r.repo, ".cenci", "config.json"), config)
	runGit(t, r.repo, "add", ".cenci/config.json")
	runGit(t, r.repo, "-c", "user.email=test@example.com", "-c", "user.name=Test", "commit", "-q", "--allow-empty", "-m", "policy")
	runGit(t, r.repo, "push", "-q", "origin", "HEAD:main")
}

// writePlan writes .plans/<name>; front holds the status line and any extra
// front-matter lines.
func (r tipRepo) writePlan(t *testing.T, name, front, body string) {
	t.Helper()
	writeTestFile(t, filepath.Join(r.repo, ".plans", name), "---\nversion: 1\nmode: ticket\nticketId: 42\nticketTitle: \"Some ticket\"\n"+
		"slug: add-thing\nisChild: false\nisLastChild: false\nparentId: null\ncreatedAt: 2026-07-20T20:00:00Z\n"+
		front+"\nplanCommitSha: deadbeefdeadbeefdeadbeefdeadbeefdeadbeef\nstalenessPaths: watch\n---\n"+body)
}

// run is one `cenci pipeline` call; env is added on top of the isolated config.
func (r tipRepo) run(t *testing.T, env []string, args ...string) (c pipelineContract, stderr string, code int) {
	t.Helper()
	full := append(append([]string{"pipeline"}, args...), "--state-dir", r.stateDir, "--repo", r.repo)
	cmd := exec.Command(binaryPath, full...)
	cmd.Env = pipelineEnvWith(r.fakeDir, append([]string{"XDG_CONFIG_HOME=" + r.configHome}, env...)...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("pipeline %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	if err := json.Unmarshal([]byte(out.String()), &c); err != nil {
		t.Fatalf("pipeline %v: stdout is not the JSON contract: %v\n%q %q", args, err, out.String(), errOut.String())
	}
	return c, errOut.String(), code
}

func (r tipRepo) step(t *testing.T, env []string, args ...string) pipelineContract {
	t.Helper()
	c, _, code := r.run(t, env, args...)
	if code != 0 {
		t.Fatalf("%v: exit = %d, want 0 (errors %v)", args, code, c.Errors)
	}
	return c
}

func (r tipRepo) policyReads(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.fakeDir, "gh.log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "api repos/o/r")
}

// assertVerdict checks an autonomous request's structured result against the
// stored record: want is the hold codes, nil for an eligible plan.
func (r tipRepo) assertVerdict(t *testing.T, c pipelineContract, kind string, want []string) {
	t.Helper()
	if want != nil {
		kind = "held"
	}
	auth := cliAuthorization(t, r.stateDir)
	if c.Decision != kind || auth["kind"] != kind || auth["planSha256"] != cliPlanHash(t, r.repo) {
		t.Fatalf("decision = %q, authorization = %v, want %s bound to the plan hash", c.Decision, auth, kind)
	}
	if _, has := auth["source"]; has {
		t.Errorf("authorization = %v, want no source on a non-human kind", auth)
	}
	raw := cliRawAuthorization(t, r.stateDir)
	var rec struct {
		Reason pipeline.HoldReason `json:"reason"`
	}
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		t.Fatalf("decode reason of %s: %v", raw, err)
	}
	reason := rec.Reason
	var codes []string
	for _, cond := range reason {
		codes = append(codes, string(cond.Code))
	}
	if !slices.Equal(codes, want) {
		t.Errorf("hold codes = %v, want %v", codes, want)
	}
	release := "run `cenci dispatch approve 42` from an attended session"
	if want == nil {
		if slices.Contains(c.NextActions, release) {
			t.Errorf("next_actions = %q, want the stage's default actions", c.NextActions)
		}
		return
	}
	if !slices.Equal(c.NextActions, []string{release}) {
		t.Errorf("next_actions = %q, want only %q", c.NextActions, release)
	}
	if !slices.ContainsFunc(c.Warnings, func(w string) bool { return strings.Contains(w, pipeline.HoldFull(reason)) }) {
		t.Errorf("warnings = %v, want one carrying %q", c.Warnings, pipeline.HoldFull(reason))
	}
}

func TestPipelinePlanAuthorization_ResolvesAttendedInStepBOrder(t *testing.T) {
	const (
		on        = `{"planning":{"attended":true}}`
		malformed = `{"planning":{"attended":"zz-yes"}}`
		queryWarn = "cenci pipeline: planning.attended query failed; treating the session as not attended\n"
	)
	for _, tc := range []struct {
		name     string
		env      []string
		config   string
		attended bool
		stderr   string
	}{
		{"CENCI_ATTENDED=1", []string{attendedEnv}, "", true, ""},
		// A query of this config would print the warning.
		{"CENCI_ATTENDED=0 makes no query", []string{unattendedEnv}, malformed, false, ""},
		{"CENCI_ATTENDED=0 from host config", []string{unattendedEnv, pipeline.AttendedOriginEnv + "=host-config"}, on, false, ""},
		{"absent, switched on", nil, on, true, ""},
		{"absent, no config", nil, "", false, ""},
		{"absent, query fails", nil, malformed, false, queryWarn},
		{"set but empty", []string{pipeline.AttendedEnv + "="}, on, false, ""},
		{"any other value", []string{pipeline.AttendedEnv + "=yes"}, on, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			if tc.config != "" {
				writeTestFile(t, filepath.Join(r.configHome, "cenci", "config.json"), tc.config)
			}
			r.step(t, tc.env, "prepare", "42")

			c, stderr, code := r.run(t, tc.env, "plan", "42", "--authorization", "lean")
			if code != 0 || stderr != tc.stderr {
				t.Fatalf("exit = %d stderr = %q, want 0 and %q", code, stderr, tc.stderr)
			}
			var want []string
			if tc.attended {
				want = []string{"attended"}
			}
			r.assertVerdict(t, c, "lean", want)
		})
	}
}

// One stderr line names a failed policy read, never the configured value; an
// absent security.sensitivePaths is an ok read and prints nothing.
func TestPipelinePlanAuthorization_NamesAFailedPolicyRead(t *testing.T) {
	const notArray = " policy read is malformed: "
	for _, tc := range []struct {
		name, security, stderr string
		want                   []string
	}{
		{name: "absent sensitivePaths", security: `{}`},
		{name: "malformed sensitivePaths", security: `{"sensitivePaths":"zz-private/*"}`, want: []string{"inconclusive"},
			stderr: "cenci pipeline: security.sensitivePaths" + notArray + "security.sensitivePaths is not an array\n"},
		{name: "malformed exemptions", security: `{"sensitivePathExemptions":"zz-private/*"}`,
			stderr: "cenci pipeline: security.sensitivePathExemptions" + notArray + "security.sensitivePathExemptions is not an array\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			r.commitConfig(t, `{"planning":{"autonomy":"lean"},"security":`+tc.security+`}`)
			env := []string{unattendedEnv}
			r.step(t, env, "prepare", "42")

			c, stderr, code := r.run(t, env, "plan", "42", "--authorization", "lean")
			if code != 0 || stderr != tc.stderr {
				t.Fatalf("exit = %d stderr = %q, want 0 and %q", code, stderr, tc.stderr)
			}
			r.assertVerdict(t, c, "lean", tc.want)
		})
	}
}

func TestPipelinePlanAuthorization_RecordsTheVerdictOfTheHashedPlan(t *testing.T) {
	env := []string{unattendedEnv}
	plan := func(front, body string) func(*testing.T, tipRepo) {
		return func(t *testing.T, r tipRepo) { r.writePlan(t, "42-add-thing.md", front, body) }
	}
	extraPlan := func(name string) func(*testing.T, tipRepo) {
		return func(t *testing.T, r tipRepo) { r.writePlan(t, name, "status: awaiting-input", sensitivePlanBody) }
	}
	sensitive := []string{"sensitive-path"}
	for _, tc := range []struct {
		name, kind string
		draft      bool // await-input before the request
		setup      func(*testing.T, tipRepo)
		want       []string
		reads      int
		refusal    string
	}{
		{name: "eligible lean", kind: "lean", reads: 1},
		{name: "eligible lean-decided", kind: "lean-decided", reads: 1},
		{name: "eligible lean-resumed", kind: "lean-resumed", draft: true, reads: 1},
		{name: "eligible trivial reads no policy", kind: "trivial"},
		{name: "disqualified plan", kind: "lean", setup: plan("status: planned", sensitivePlanBody), want: sensitive, reads: 1},
		{name: "front matter claiming approval: lean", kind: "lean", setup: plan("status: planned\napproval: lean", sensitivePlanBody), want: sensitive, reads: 1},
		{name: "a lean record bound to earlier plan bytes", kind: "lean", setup: func(t *testing.T, r tipRepo) {
			r.step(t, env, "plan", "42", "--authorization", "lean")
			r.writePlan(t, "42-add-thing.md", "status: planned", sensitivePlanBody)
		}, want: sensitive, reads: 2},
		{name: "awaiting-input plan", kind: "lean", setup: plan("status: awaiting-input", tipPlanBody), want: []string{"escalated"}, reads: 1},
		// Otherwise eligible: only the status turns this lean-resumed verdict into a hold.
		{name: "awaiting-input draft resumed", kind: "lean-resumed", draft: true, setup: plan("status: awaiting-input", tipPlanBody), want: []string{"escalated"}, reads: 1},
		{name: "unconfirmed tip", kind: "lean", setup: func(t *testing.T, r tipRepo) {
			runGit(t, r.repo, "remote", "set-url", "origin", "file:///nonexistent/o/r.git")
		}, want: []string{"interactive", "inconclusive"}, reads: 1},
		{name: "dot-prefixed plan files are ignored", kind: "lean", setup: extraPlan(".42-add-thing.candidate.md"), reads: 1},
		{name: "several plan files", kind: "lean", setup: extraPlan("42-other.md"), refusal: "multiple plan files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			r.step(t, env, "prepare", "42")
			if tc.draft {
				r.step(t, env, "await-input", "42")
			}
			if tc.setup != nil {
				tc.setup(t, r)
			}
			statePath := filepath.Join(r.stateDir, "42.json")
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}

			c, _, code := r.run(t, env, "plan", "42", "--authorization", tc.kind)
			if got := r.policyReads(t); got != tc.reads {
				t.Errorf("policy reads = %d, want %d", got, tc.reads)
			}
			if tc.refusal != "" {
				after, err := os.ReadFile(statePath)
				if code != 1 || !strings.Contains(strings.Join(c.Errors, " "), tc.refusal) || err != nil || string(after) != string(before) {
					t.Fatalf("exit = %d errors = %v state = %s, want %q refused with the state untouched", code, c.Errors, after, tc.refusal)
				}
				return
			}
			if code != 0 || c.State != "waiting_for_plan_approval" {
				t.Fatalf("exit = %d state = %q errors = %v, want 0 at waiting_for_plan_approval", code, c.State, c.Errors)
			}
			r.assertVerdict(t, c, tc.kind, tc.want)
		})
	}
}

// cliRawAuthorization returns the authorization field's stored bytes.
func cliRawAuthorization(t *testing.T, stateDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stateDir, "42.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Authorization json.RawMessage `json:"authorization"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return string(s.Authorization)
}

func TestPipelinePlanAuthorization_RepeatLeavesTheRecordAndApproveFollowsIt(t *testing.T) {
	env := []string{unattendedEnv}
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"eligible", tipPlanBody, nil},
		{"computed hold", sensitivePlanBody, []string{"sensitive-path"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTipRepo(t)
			r.writePlan(t, "42-add-thing.md", "status: planned", tc.body)
			r.step(t, env, "prepare", "42")
			r.step(t, env, "plan", "42", "--authorization", "lean")
			// Age the timestamp, so a rewrite within the same second shows.
			statePath := filepath.Join(r.stateDir, "42.json")
			state, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, statePath, regexp.MustCompile(`("recordedAt":\s*")[^"]*`).ReplaceAllString(string(state), "${1}2000-01-01T00:00:00Z"))
			before, reads := cliRawAuthorization(t, r.stateDir), r.policyReads(t)

			for _, again := range [][]string{env, {attendedEnv}} {
				c := r.step(t, again, "plan", "42", "--authorization", "lean")
				r.assertVerdict(t, c, "lean", tc.want)
				if got := cliRawAuthorization(t, r.stateDir); got != before {
					t.Errorf("%v: authorization = %s, want it unchanged (%s)", again, got, before)
				}
			}
			if got := r.policyReads(t); got != reads {
				t.Errorf("policy reads = %d after the repeats, want %d", got, reads)
			}

			c, _, code := r.run(t, env, "plan", "42", "--approve")
			if tc.want == nil {
				if code != 0 || c.State != "plan_approved" {
					t.Errorf("approve: exit = %d state = %q errors = %v, want plan_approved", code, c.State, c.Errors)
				}
			} else if code != 1 || c.State != "waiting_for_plan_approval" || cliRawAuthorization(t, r.stateDir) != before {
				t.Errorf("approve: exit = %d state = %q, want the held plan refused", code, c.State)
			}
		})
	}
}

// sensitiveTipConfig is the tip config after it gains a glob that matches
// tipPlanBody's watch/internal/foo.go.
const sensitiveTipConfig = `{"planning":{"autonomy":"lean"},"security":{"sensitivePaths":["watch/int*"]}}`

const releaseCommand42 = "`cenci dispatch approve 42`"

// The approve re-check reads tip policy afresh (#2056): a glob added after the
// lean record was written refuses the approve and saves a redacted hold.
func TestPipelinePlanApprove_UnattendedRechecksTheTipPolicy(t *testing.T) {
	env := []string{unattendedEnv}
	r := newTipRepo(t)
	r.step(t, env, "prepare", "42")
	r.step(t, env, "plan", "42", "--authorization", "lean")
	r.commitConfig(t, sensitiveTipConfig)

	c, _, code := r.run(t, env, "plan", "42", "--approve")
	errs := strings.Join(c.Errors, " ")
	if code != 1 || c.State != "waiting_for_plan_approval" || !strings.Contains(errs, "awaiting human plan review") || !strings.Contains(errs, releaseCommand42) {
		t.Fatalf("approve: exit = %d state = %q errors = %v, want a held refusal naming the release command", code, c.State, c.Errors)
	}
	raw := cliRawAuthorization(t, r.stateDir)
	if auth := cliAuthorization(t, r.stateDir); auth["kind"] != "held" || !strings.Contains(raw, "security.sensitivePaths") {
		t.Errorf("authorization = %s, want held with the pattern security.sensitivePaths", raw)
	}
	if strings.Contains(raw, "watch/int*") || strings.Contains(errs, "watch/int*") {
		t.Errorf("the configured glob leaked: record %s errors %v", raw, c.Errors)
	}
}

// A hold recorded at plan_approved refuses an unattended execute (#2056).
func TestPipelineExecute_UnattendedRefusesAHeldRecord(t *testing.T) {
	env := []string{unattendedEnv}
	r := newTipRepo(t)
	r.step(t, env, "prepare", "42")
	r.step(t, env, "plan", "42", "--authorization", "lean")
	r.step(t, env, "plan", "42", "--approve")
	r.step(t, env, "plan", "42", "--authorization", "held")

	c, _, code := r.run(t, env, "execute", "42")
	errs := strings.Join(c.Errors, " ")
	if code != 1 || c.State != "plan_approved" || !strings.Contains(errs, "execute for #42: awaiting human plan review") || !strings.Contains(errs, releaseCommand42) {
		t.Fatalf("execute: exit = %d state = %q errors = %v, want a held refusal naming the release command", code, c.State, c.Errors)
	}
}

func assertHeld(t *testing.T, c pipelineContract, exitErr *exec.ExitError, wantState string) {
	t.Helper()
	if exitErr == nil || exitErr.ExitCode() != 1 {
		t.Fatalf("plan --approve: exit = %v, want 1 (domain error)", exitErr)
	}
	if len(c.Errors) == 0 {
		t.Error("plan --approve refused with errors[] = [], want the reason")
	}
	if c.State != wantState {
		t.Errorf("state = %q, want %q", c.State, wantState)
	}
	assertArraysNonNil(t, "plan --approve (held)", c)
}

// TestPipelinePlanApprove_UnattendedHold_EachStartForm pins the execution-time
// hold for the three ways a session can reach Phase 2's `plan <id> --approve`.
// The binary cannot tell the forms apart (they differ only in how the state
// got there), so each is reproduced by the state it leaves behind. Every one
// must exit 1 with errors[] and leave the persisted stage untouched.
func TestPipelinePlanApprove_UnattendedHold_EachStartForm(t *testing.T) {
	unattended := []string{unattendedEnv}

	t.Run("plan-file path: held record from the New Plan fallback", func(t *testing.T) {
		fakeDir := t.TempDir()
		writeFakeGh(t, fakeDir, false)
		stateDir := t.TempDir()
		planRepo := planRepoForCLITest(t)
		cliStep(t, fakeDir, unattended, stateDir, planRepo, "prepare", "42")
		cliStep(t, fakeDir, unattended, stateDir, planRepo, "plan", "42", "--authorization", "held")

		c, _, exitErr := runPipelineCLIWith(t, fakeDir, unattended, "plan", "42", "--approve", "--state-dir", stateDir, "--repo", planRepo)
		assertHeld(t, c, exitErr, "waiting_for_plan_approval")
		if auth := cliAuthorization(t, stateDir); auth["kind"] != "held" {
			t.Errorf("authorization = %v, want it left held", auth)
		}
	})

	t.Run("bare numeric ticket: nothing recorded, the plan file alone is not a review", func(t *testing.T) {
		fakeDir := t.TempDir()
		writeFakeGh(t, fakeDir, false)
		stateDir := t.TempDir()
		planRepo := planRepoForCLITest(t)

		c, _, exitErr := runPipelineCLIWith(t, fakeDir, unattended, "plan", "42", "--approve", "--state-dir", stateDir, "--repo", planRepo)
		assertHeld(t, c, exitErr, "new")
		if _, err := os.Stat(filepath.Join(stateDir, "42.json")); !os.IsNotExist(err) {
			t.Errorf("state file stat err = %v, want none created by a refused self-adoption", err)
		}
	})

	t.Run("resume argument: human approval no longer matches the plan", func(t *testing.T) {
		fakeDir := t.TempDir()
		writeFakeGh(t, fakeDir, false)
		stateDir := t.TempDir()
		planRepo := planRepoForCLITest(t)
		cliStep(t, fakeDir, nil, stateDir, planRepo, "prepare", "42")
		cliStep(t, fakeDir, nil, stateDir, planRepo, "plan", "42", "--authorization", "held")
		cliStep(t, fakeDir, []string{attendedEnv}, stateDir, planRepo, "plan", "42", "--approve")
		// The session crashed after the approval; the stage is rolled back to
		// the review gate the way a re-plan leaves it, and the plan then changes.
		statePath := filepath.Join(stateDir, "42.json")
		raw, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("read state: %v", err)
		}
		rolledBack := strings.Replace(string(raw), `"stage": "plan_approved"`, `"stage": "waiting_for_plan_approval"`, 1)
		if err := os.WriteFile(statePath, []byte(rolledBack), 0o644); err != nil {
			t.Fatalf("roll back stage: %v", err)
		}
		planPath := filepath.Join(planRepo, ".plans", "42-add-thing.md")
		edited, err := os.ReadFile(planPath)
		if err != nil {
			t.Fatalf("read plan: %v", err)
		}
		if err := os.WriteFile(planPath, append(edited, []byte("\nedited after approval\n")...), 0o644); err != nil {
			t.Fatalf("edit plan: %v", err)
		}

		c, _, exitErr := runPipelineCLIWith(t, fakeDir, unattended, "plan", "42", "--approve", "--state-dir", stateDir, "--repo", planRepo)
		assertHeld(t, c, exitErr, "waiting_for_plan_approval")
	})
}

// TestPipelinePlanApprove_UnattendedLegitimatePaths_ReachPlanApprovedInOneSession
// runs the four autonomous approval paths end to end in the unattended posture
// each: persist with the path's kind, then the execution-boundary approve.
func TestPipelinePlanApprove_UnattendedLegitimatePaths_ReachPlanApprovedInOneSession(t *testing.T) {
	for _, kind := range []string{"lean", "trivial", "lean-resumed", "lean-decided"} {
		t.Run(kind, func(t *testing.T) {
			r := newTipRepo(t)
			env := []string{unattendedEnv}

			r.step(t, env, "prepare", "42")
			if kind == "lean-resumed" {
				r.step(t, env, "await-input", "42")
			}
			r.step(t, env, "plan", "42", "--authorization", kind)
			c := r.step(t, env, "plan", "42", "--approve")
			if c.State != "plan_approved" || len(c.Errors) != 0 {
				t.Errorf("state = %q errors = %v, want plan_approved with none", c.State, c.Errors)
			}
			if auth := cliAuthorization(t, r.stateDir); auth["kind"] != kind {
				t.Errorf("authorization = %v, want the %s record left as the path wrote it", auth, kind)
			}
			if c := r.step(t, env, "execute", "42"); c.State != "executed" {
				t.Errorf("execute: state = %q, want executed", c.State)
			}
		})
	}
}

func TestPipelinePlanApprove_AttendedAgainstHeldRecordsHumanAndAdvances(t *testing.T) {
	fakeDir := t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir := t.TempDir()
	planRepo := planRepoForCLITest(t)
	cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "prepare", "42")
	cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "plan", "42", "--authorization", "held")

	c := cliStep(t, fakeDir, []string{attendedEnv}, stateDir, planRepo, "plan", "42", "--approve")
	if c.State != "plan_approved" {
		t.Errorf("state = %q, want plan_approved", c.State)
	}
	auth := cliAuthorization(t, stateDir)
	if auth["kind"] != "human" || auth["source"] != "attended-launch" || auth["planSha256"] != cliPlanHash(t, planRepo) {
		t.Errorf("authorization = %v, want human/attended-launch bound to the plan hash", auth)
	}
}

// -- hold reason (#1695) ------------------------------------------------------------
//
// `plan --authorization held --hold-reason <code> [--hold-match
// <code>:<pattern>=<location>]` records why a plan was held. Black-box through
// the built binary: exit 2 and an untouched state file for every usage refusal,
// and the stored `reason` shape for the accepted forms.

const (
	cliHoldMatchAuth = "sensitive-path:*auth*=src/auth/x.go"
	cliHoldMatchDrop = "destructive-signal:drop table=### Files to Modify"
)

// cliPreparedState prepares ticket 42 and returns its state dir and plan repo.
func cliPreparedState(t *testing.T) (fakeDir, stateDir, planRepo string) {
	t.Helper()
	fakeDir = t.TempDir()
	writeFakeGh(t, fakeDir, false)
	stateDir = t.TempDir()
	planRepo = planRepoForCLITest(t)
	cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "prepare", "42")
	return fakeDir, stateDir, planRepo
}

// cliHoldReason returns the decoded `reason` of ticket 42's authorization and
// whether the field is present at all.
func cliHoldReason(t *testing.T, stateDir string) ([]map[string]any, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stateDir, "42.json"))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var s struct {
		Authorization map[string]json.RawMessage `json:"authorization"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	raw, has := s.Authorization["reason"]
	if !has {
		return nil, false
	}
	var reason []map[string]any
	if err := json.Unmarshal(raw, &reason); err != nil {
		t.Fatalf("decode reason %s: %v", raw, err)
	}
	return reason, true
}

func TestPipelineHold_UsageErrors_Exit2AndStateIsByteIdentical(t *testing.T) {
	longLoc := "sensitive-path:*auth*=" + strings.Repeat("a", 257)
	cases := []struct {
		name string
		args []string
		// echoed is a raw value the refusal must never print.
		echoed string
	}{
		{"reason with no authorization", []string{"plan", "42", "--hold-reason", "size"}, ""},
		{"match with no authorization", []string{"plan", "42", "--hold-match", cliHoldMatchAuth}, ""},
		{"reason with lean", []string{"plan", "42", "--authorization", "lean", "--hold-reason", "size"}, ""},
		{"reason with trivial", []string{"plan", "42", "--authorization", "trivial", "--hold-reason", "size"}, ""},
		{"reason with lean-resumed", []string{"plan", "42", "--authorization", "lean-resumed", "--hold-reason", "size"}, ""},
		{"reason with lean-decided", []string{"plan", "42", "--authorization", "lean-decided", "--hold-reason", "size"}, ""},
		{"reason with --approve", []string{"plan", "42", "--approve", "--hold-reason", "size"}, ""},
		{"reason with --approve and held", []string{"plan", "42", "--approve", "--authorization", "held", "--hold-reason", "size"}, ""},
		{"reason on execute", []string{"execute", "42", "--authorization", "held", "--hold-reason", "size"}, ""},
		{"reason on prepare", []string{"prepare", "42", "--hold-reason", "size"}, ""},
		{"unknown code", []string{"plan", "42", "--authorization", "held", "--hold-reason", "zz-unknown-code"}, "zz-unknown-code"},
		{"empty code", []string{"plan", "42", "--authorization", "held", "--hold-reason", ""}, ""},
		{"missing value", []string{"plan", "42", "--authorization", "held", "--hold-reason"}, ""},
		{"match without a reason", []string{"plan", "42", "--authorization", "held", "--hold-match", cliHoldMatchAuth}, ""},
		{"match code missing from the reasons", []string{"plan", "42", "--authorization", "held", "--hold-reason", "size", "--hold-match", cliHoldMatchAuth}, ""},
		{"match code is not a pattern code", []string{"plan", "42", "--authorization", "held", "--hold-reason", "open-question", "--hold-match", "open-question:*auth*=src/x.go"}, ""},
		{"match without a colon", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "zz-nocolon"}, "zz-nocolon"},
		{"match without an equals", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "sensitive-path:*auth*"}, ""},
		{"pattern with a forbidden character", []string{"plan", "42", "--authorization", "held", "--hold-reason", "destructive-signal", "--hold-match", "destructive-signal:zz;bad=### Risks"}, "zz;bad"},
		{"pattern longer than 64", []string{"plan", "42", "--authorization", "held", "--hold-reason", "destructive-signal", "--hold-match", "destructive-signal:" + strings.Repeat("a", 65) + "=### Risks"}, ""},
		{"empty location", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "sensitive-path:*auth*="}, ""},
		{"location longer than 256 bytes", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", longLoc}, ""},
		{"location with ESC", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "sensitive-path:*auth*=src/\x1b[31mx.go"}, "\x1b"},
		{"location with DEL", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "sensitive-path:*auth*=src/\x7fx.go"}, ""},
		{"location with a C1 control", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "sensitive-path:*auth*=src/\u0085x.go"}, "\u0085"},
		{"sensitive-path pattern is a config glob", []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", "sensitive-path:internal/*zzglob*=src/x.go"}, "zzglob"},
		{"destructive-signal location is not a scanned heading", []string{"plan", "42", "--authorization", "held", "--hold-reason", "destructive-signal", "--hold-match", "destructive-signal:drop table=zz/loc.sql"}, "zz/loc.sql"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeDir, stateDir, planRepo := cliPreparedState(t)
			cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "plan", "42", "--authorization", "lean")
			before, err := os.ReadFile(filepath.Join(stateDir, "42.json"))
			if err != nil {
				t.Fatalf("read state: %v", err)
			}

			args := append(append([]string{"pipeline"}, tc.args...), "--state-dir", stateDir, "--repo", planRepo)
			cmd := exec.Command(binaryPath, args...)
			cmd.Env = pipelineEnvWith(fakeDir, unattendedEnv)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			runErr := cmd.Run()
			exitErr, ok := runErr.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != 2 {
				t.Fatalf("exit = %v, want 2", runErr)
			}
			if !strings.Contains(stderr.String(), usageMarker) {
				t.Errorf("stderr = %q, want pipeline's usage hint", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty for a usage error", stdout.String())
			}
			if tc.echoed != "" && strings.Contains(stderr.String()+stdout.String(), tc.echoed) {
				t.Errorf("output echoes the rejected raw value %q: %q", tc.echoed, stderr.String())
			}
			after, err := os.ReadFile(filepath.Join(stateDir, "42.json"))
			if err != nil {
				t.Fatalf("re-read state: %v", err)
			}
			if string(before) != string(after) {
				t.Errorf("a usage error changed the state file:\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}
}

// A refused hold flag exits 2 with its reason on stderr (the skill's exit-2 retry
// reads it to tell a refused flag from an old binary), and the reason names the
// rule only: the rejected raw value is never echoed.
func TestPipelineHold_RefusalNamesTheReasonOnStderrWithoutTheRawValue(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		want   string
		echoed string
	}{
		{"unknown code", []string{"plan", "42", "--authorization", "held", "--hold-reason", "zz-unknown-code"}, "--hold-reason is not one of", "zz-unknown-code"},
		{"match code missing from the reasons", []string{"plan", "42", "--authorization", "held", "--hold-reason", "size", "--hold-match", cliHoldMatchAuth}, "--hold-match names a code that --hold-reason does not", "src/auth/x.go"},
		{"reason with lean", []string{"plan", "42", "--authorization", "lean", "--hold-reason", "size"}, "apply to --authorization held only", ""},
		{"pattern with a forbidden character", []string{"plan", "42", "--authorization", "held", "--hold-reason", "destructive-signal", "--hold-match", "destructive-signal:zz;bad=### Risks"}, "a match pattern is not 1 to 64 characters", "zz;bad"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeDir, stateDir, planRepo := cliPreparedState(t)
			args := append(append([]string{"pipeline"}, tc.args...), "--state-dir", stateDir, "--repo", planRepo)
			cmd := exec.Command(binaryPath, args...)
			cmd.Env = pipelineEnvWith(fakeDir, unattendedEnv)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			runErr := cmd.Run()
			exitErr, ok := runErr.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != 2 {
				t.Fatalf("exit = %v, want 2", runErr)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want the refusal reason %q", stderr.String(), tc.want)
			}
			if !strings.Contains(stderr.String(), usageMarker) {
				t.Errorf("stderr = %q, want pipeline's usage hint too", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty for a usage error", stdout.String())
			}
			if tc.echoed != "" && strings.Contains(stderr.String(), tc.echoed) {
				t.Errorf("stderr echoes the rejected raw value %q: %q", tc.echoed, stderr.String())
			}
		})
	}
}

func TestPipelineHold_UsageLineNamesTheFlags(t *testing.T) {
	cmd := exec.Command(binaryPath, "pipeline")
	cmd.Env = pipelineEnvWith("")
	out, _ := cmd.CombinedOutput()
	for _, want := range []string{"--hold-reason", "--hold-match"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("usage = %q, want it to name %s", out, want)
		}
	}
}

func TestPipelineHold_ReasonIsRecordedWithItsMatches(t *testing.T) {
	fakeDir, stateDir, planRepo := cliPreparedState(t)
	c := cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "plan", "42", "--authorization", "held",
		"--hold-reason", "sensitive-path", "--hold-reason", "open-question", "--hold-reason", "destructive-signal",
		"--hold-match", cliHoldMatchAuth, "--hold-match", cliHoldMatchDrop)
	if c.State != "waiting_for_plan_approval" {
		t.Errorf("state = %q, want waiting_for_plan_approval", c.State)
	}
	auth := cliAuthorization(t, stateDir)
	if auth["kind"] != "held" || auth["planSha256"] != cliPlanHash(t, planRepo) {
		t.Errorf("authorization = %v, want held bound to the plan's SHA-256", auth)
	}
	reason, has := cliHoldReason(t, stateDir)
	if !has || len(reason) != 3 {
		t.Fatalf("reason = %v, want three conditions", reason)
	}
	codes := []any{reason[0]["code"], reason[1]["code"], reason[2]["code"]}
	if codes[0] != "sensitive-path" || codes[1] != "open-question" || codes[2] != "destructive-signal" {
		t.Errorf("codes = %v, want them in the order given", codes)
	}
	m0, _ := reason[0]["matches"].([]any)
	if len(m0) != 1 || m0[0].(map[string]any)["pattern"] != "*auth*" || m0[0].(map[string]any)["location"] != "src/auth/x.go" {
		t.Errorf("sensitive-path matches = %v, want *auth* at src/auth/x.go", reason[0]["matches"])
	}
	if _, has := reason[1]["matches"]; has {
		t.Errorf("open-question carries matches: %v", reason[1])
	}
	m2, _ := reason[2]["matches"].([]any)
	if len(m2) != 1 || m2[0].(map[string]any)["pattern"] != "drop table" || m2[0].(map[string]any)["location"] != "### Files to Modify" {
		t.Errorf("destructive-signal matches = %v, want drop table under ### Files to Modify", reason[2]["matches"])
	}
}

func TestPipelineHold_EachCodeIsAccepted(t *testing.T) {
	for _, code := range []string{"sensitive-path", "destructive-signal", "open-question", "size", "attended", "interactive", "escalated", "inconclusive"} {
		t.Run(code, func(t *testing.T) {
			fakeDir, stateDir, planRepo := cliPreparedState(t)
			cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "plan", "42", "--authorization", "held", "--hold-reason", code)
			reason, has := cliHoldReason(t, stateDir)
			if !has || len(reason) != 1 || reason[0]["code"] != code {
				t.Errorf("reason = %v, want exactly the %s condition", reason, code)
			}
		})
	}
}

func TestPipelineHold_NoReasonFlagsRecordsAHeldRecordWithoutAReasonField(t *testing.T) {
	fakeDir, stateDir, planRepo := cliPreparedState(t)
	cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "plan", "42", "--authorization", "held", "--hold-reason", "size")
	cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, "plan", "42", "--authorization", "held")

	if auth := cliAuthorization(t, stateDir); auth["kind"] != "held" {
		t.Fatalf("authorization = %v, want held", auth)
	}
	if reason, has := cliHoldReason(t, stateDir); has {
		t.Errorf("reason = %v, want none: a bare held call replaces the earlier reason and records no field", reason)
	}
}

func TestPipelineHold_TwentyFiveMatchesStoreTwentyAndFiveOmitted(t *testing.T) {
	fakeDir, stateDir, planRepo := cliPreparedState(t)
	args := []string{"plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path"}
	for i := 0; i < 25; i++ {
		args = append(args, "--hold-match", "sensitive-path:*auth*=src/auth/f"+strings.Repeat("x", i%3)+string(rune('a'+i))+".go")
	}
	cliStep(t, fakeDir, []string{unattendedEnv}, stateDir, planRepo, args...)

	reason, has := cliHoldReason(t, stateDir)
	if !has || len(reason) != 1 {
		t.Fatalf("reason = %v, want one condition", reason)
	}
	matches, _ := reason[0]["matches"].([]any)
	if len(matches) != 20 {
		t.Errorf("stored %d matches, want 20", len(matches))
	}
	if reason[0]["omitted"] != float64(5) {
		t.Errorf("omitted = %v, want 5", reason[0]["omitted"])
	}
}

func TestPipelineHold_ReasonedHoldSurvivesAutonomousRetryAndBlocksUnattendedApprove(t *testing.T) {
	fakeDir, stateDir, planRepo := cliPreparedState(t)
	env := []string{unattendedEnv}
	cliStep(t, fakeDir, env, stateDir, planRepo, "plan", "42", "--authorization", "held", "--hold-reason", "sensitive-path", "--hold-match", cliHoldMatchAuth)
	before := cliRawAuthorization(t, stateDir)

	c := cliStep(t, fakeDir, env, stateDir, planRepo, "plan", "42", "--authorization", "lean-resumed")
	if c.Decision != "held" {
		t.Errorf("decision = %q, want held", c.Decision)
	}
	if got := cliRawAuthorization(t, stateDir); got != before {
		t.Errorf("authorization = %s, want the reasoned hold unchanged (%s)", got, before)
	}
	refused, _, exitErr := runPipelineCLIWith(t, fakeDir, env, "plan", "42", "--approve", "--state-dir", stateDir, "--repo", planRepo)
	assertHeld(t, refused, exitErr, "waiting_for_plan_approval")
}
