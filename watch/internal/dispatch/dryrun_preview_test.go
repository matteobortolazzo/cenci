package dispatch

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// dryRunPass loads a one-repo fleet config through LoadConfig (so the validated
// stopQuestions value is what dispatch consumes, #824) and runs a dry-run pass
// over the dispatchable ticket, which mutate may reshape first. It returns the
// decisions, the printed log and the pass error. Nothing may spawn, claim or
// label in a dry run, whatever it previews.
func dryRunPass(t *testing.T, fragment string, mutate func(*dispatchDeps)) ([]Decision, string, error) {
	t.Helper()
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())

	path := filepath.Join(t.TempDir(), "config.json")
	writeFile(t, path, `{"dispatch":{"repos":[{"repo":"o/r","session":"test-session"`+fragment+`}]}}`)
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg := dispatchTestConfig()
	cfg.Repos = loaded.Repos

	failOnSpawn(t)
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	deps := dispatchableDeps(now)
	mutate(&deps)

	mut := &fakeMutator{}
	var buf bytes.Buffer
	decisions, err := applyDispatch(cfg, deps, fakeController{}, mut, true, &buf)
	for _, d := range decisions {
		if d.Spawned {
			t.Errorf("a dry run marked the decision Spawned: %+v", d)
		}
	}
	if len(mut.labelEdits) != 0 || len(mut.comments) != 0 {
		t.Errorf("a dry run mutated the ticket: labels %+v comments %+v", mut.labelEdits, mut.comments)
	}
	return decisions, buf.String(), err
}

// dryRunPreviewOutput runs a dry-run pass over a ticket that dispatches and
// returns the printed log.
func dryRunPreviewOutput(t *testing.T, fragment, agent string) string {
	t.Helper()
	decisions, log, err := dryRunPass(t, fragment, func(d *dispatchDeps) { d.Tickets[0].Agent = agent })
	if err != nil {
		t.Fatalf("applyDispatch dry run returned unexpected error: %v\nlog:\n%s", err, log)
	}
	if len(decisions) != 1 || decisions[0].Action != ActionDispatch {
		t.Fatalf("decisions = %+v, want one dispatch\nlog:\n%s", decisions, log)
	}
	return log
}

// commandLine returns the `command:` line of the preview, failing when the
// dry-run log carries none.
func commandLine(t *testing.T, log string) string {
	t.Helper()
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "command: ") {
			return line
		}
	}
	t.Fatalf("dry-run log has no `command:` preview line:\n%s", log)
	return ""
}

// TestDispatchDryRunPreviewsPaneSpawnCommand covers #1630's P18 at the dispatch
// call site: a dry-run dispatch for a `pane` repo prints the spawn command the
// real launch would run, with CENCI_STOP_QUESTIONS=pane next to CENCI_ATTENDED=0.
func TestDispatchDryRunPreviewsPaneSpawnCommand(t *testing.T) {
	log := dryRunPreviewOutput(t, `,"stopQuestions":"pane"`, "")
	cmd := commandLine(t, log)
	if !strings.Contains(cmd, "CENCI_ATTENDED=0 CENCI_STOP_QUESTIONS=pane ") {
		t.Errorf("dry-run preview command = %q, want CENCI_ATTENDED=0 CENCI_STOP_QUESTIONS=pane together", cmd)
	}
}

// TestDispatchDryRunPreviewOmitsStopQuestionsOffPane is the negative control: a
// ticket repo, a repo without the key and a Codex launch of a pane repo all
// preview the unchanged CENCI_ATTENDED=0 command with no CENCI_STOP_QUESTIONS.
func TestDispatchDryRunPreviewOmitsStopQuestionsOffPane(t *testing.T) {
	for _, tt := range []struct {
		name     string
		fragment string
		agent    string
	}{
		{"ticket repo", `,"stopQuestions":"ticket"`, ""},
		{"repo without the key", ``, ""},
		{"pane repo, codex ticket (P16)", `,"stopQuestions":"pane"`, "codex"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log := dryRunPreviewOutput(t, tt.fragment, tt.agent)
			cmd := commandLine(t, log)
			if strings.Contains(cmd, "CENCI_STOP_QUESTIONS") {
				t.Errorf("dry-run preview command = %q, want no CENCI_STOP_QUESTIONS", cmd)
			}
			if !strings.Contains(cmd, "CENCI_ATTENDED=0 ") {
				t.Errorf("dry-run preview command = %q, want the CENCI_ATTENDED=0 pin", cmd)
			}
		})
	}
}

// stubPreviewFn replaces the preview seam for one test, restoring the hermetic
// default afterwards, and returns a pointer to the number of calls it received.
func stubPreviewFn(t *testing.T, fn func(run.Opts, run.Controller) error) *int {
	t.Helper()
	prev := previewFn
	calls := 0
	previewFn = func(o run.Opts, c run.Controller) error {
		calls++
		return fn(o, c)
	}
	t.Cleanup(func() { previewFn = prev })
	return &calls
}

// TestDispatchDryRunSkippedDecisionPrintsNoCommandPreview pins that only a
// decision that would launch is previewed: a skipped ticket prints its decision
// line and no `command:` line, and never reaches the preview seam.
func TestDispatchDryRunSkippedDecisionPrintsNoCommandPreview(t *testing.T) {
	calls := stubPreviewFn(t, func(run.Opts, run.Controller) error {
		t.Error("a skipped decision must not reach the launch preview")
		return nil
	})

	decisions, log, err := dryRunPass(t, `,"stopQuestions":"pane"`, func(d *dispatchDeps) {
		d.Tickets[0].Assignees = []string{"someone-else"}
	})
	if err != nil {
		t.Fatalf("applyDispatch dry run returned unexpected error: %v\nlog:\n%s", err, log)
	}
	if len(decisions) != 1 || decisions[0].Action != ActionSkip {
		t.Fatalf("decisions = %+v, want one skip\nlog:\n%s", decisions, log)
	}
	if !strings.Contains(log, "assigned to @someone-else") {
		t.Errorf("log lacks the skip reason, so the skip branch was not reached:\n%s", log)
	}
	if strings.Contains(log, "command: ") || strings.Contains(log, "dry-run launch preview") {
		t.Errorf("a skipped decision printed a launch preview:\n%s", log)
	}
	if *calls != 0 {
		t.Errorf("preview seam called %d times for a skipped decision, want 0", *calls)
	}
}

// TestDispatchDryRunPreviewFailureIsNonFatal pins that a preview that cannot be
// built is logged and never fails the pass, so a dry run still exits 0.
func TestDispatchDryRunPreviewFailureIsNonFatal(t *testing.T) {
	const reason = "no such template"
	calls := stubPreviewFn(t, func(run.Opts, run.Controller) error { return errors.New(reason) })

	decisions, log, err := dryRunPass(t, `,"stopQuestions":"pane"`, func(*dispatchDeps) {})
	if err != nil {
		t.Fatalf("a failed preview made the dry-run pass fail: %v\nlog:\n%s", err, log)
	}
	if len(decisions) != 1 || decisions[0].Action != ActionDispatch {
		t.Fatalf("decisions = %+v, want one dispatch\nlog:\n%s", decisions, log)
	}
	if *calls != 1 {
		t.Fatalf("preview seam called %d times, want 1", *calls)
	}
	if !strings.Contains(log, "launch preview unavailable: "+reason) {
		t.Errorf("log lacks `launch preview unavailable: %s`:\n%s", reason, log)
	}
	if strings.Contains(log, "command: ") {
		t.Errorf("a failed preview still printed a command line:\n%s", log)
	}
}
