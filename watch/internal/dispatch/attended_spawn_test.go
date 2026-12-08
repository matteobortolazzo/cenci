package dispatch

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// TestApplyDispatchSpawnsUnattended covers #1087's defense-in-depth AC at the
// call site the #824 rule cares about: applyDispatch must actually SET
// run.Opts.Unattended, not merely have the option available. run.Run turns
// that flag into a CENCI_ATTENDED=0 pin in the spawned window's environment,
// which the sandbox launcher then honors over the host planning.attended flag
// (watch/internal/sandbox/launcher/attended_test.go covers that half). Without
// the flag wired in here, a mid-flight `cenci planning attended on` would let
// a dispatched session route into an interactive AskUserQuestion inside a
// detached tmux window and wait there forever with the ticket on Working.
func TestApplyDispatchSpawnsUnattended(t *testing.T) {
	var captured []run.Opts
	stubRunFn(t, func(o run.Opts, _ run.Controller) error {
		captured = append(captured, o)
		return nil
	})

	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
	var buf bytes.Buffer

	if _, err := applyDispatch(dispatchTestConfig(), dispatchableDeps(now), fakeController{}, &fakeMutator{}, false, &buf); err != nil {
		t.Fatalf("applyDispatch returned unexpected error: %v", err)
	}

	if len(captured) != 1 {
		t.Fatalf("expected 1 spawn, got %d: %+v", len(captured), captured)
	}
	if !captured[0].Unattended {
		t.Errorf("dispatch spawn Opts.Unattended = false, want true; got %+v", captured[0])
	}
	if captured[0].StopQuestionsPane {
		t.Errorf("dispatch spawn of a repo with no stopQuestions set Opts.StopQuestionsPane, want false; got %+v", captured[0])
	}
}

// TestApplyDispatchStopQuestionsPaneForClaudeOnly covers #1630's P2 and P16 at the
// #824 call site: the pane option must be read from a config LoadConfig
// actually validated, and applyDispatch must wire it into run.Opts for a Claude
// launch of a `pane` repo only. The config goes through LoadConfig (not a
// hand-built RepoConfig) so a validated value that never reaches the spawn is
// a failure here. Pane mode always rides on the unattended pin (P17).
func TestApplyDispatchStopQuestionsPaneForClaudeOnly(t *testing.T) {
	for _, tt := range []struct {
		name     string
		fragment string // extra repos[0] keys in the fleet config
		agent    string // the ticket's agent: label; empty uses the config default (claude)
		want     bool
	}{
		{"pane repo, claude default agent", `,"stopQuestions":"pane"`, "", true},
		{"pane repo, explicit claude label", `,"stopQuestions":"pane"`, "claude", true},
		{"ticket repo", `,"stopQuestions":"ticket"`, "", false},
		{"repo without the key", ``, "", false},
		{"null key", `,"stopQuestions":null`, "", false},
		{"pane repo, codex ticket (P16)", `,"stopQuestions":"pane"`, "codex", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			body := `{"dispatch":{"repos":[{"repo":"o/r","session":"test-session"` + tt.fragment + `}]}}`
			writeFile(t, path, body)
			loaded, err := LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			cfg := dispatchTestConfig()
			cfg.Repos = loaded.Repos

			var captured []run.Opts
			stubRunFn(t, func(o run.Opts, _ run.Controller) error {
				captured = append(captured, o)
				return nil
			})
			now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)
			deps := dispatchableDeps(now)
			deps.Tickets[0].Agent = tt.agent

			var buf bytes.Buffer
			if _, err := applyDispatch(cfg, deps, fakeController{}, &fakeMutator{}, false, &buf); err != nil {
				t.Fatalf("applyDispatch returned unexpected error: %v", err)
			}
			if len(captured) != 1 {
				t.Fatalf("expected 1 spawn, got %d: %+v\nlog:\n%s", len(captured), captured, buf.String())
			}
			if got := captured[0].StopQuestionsPane; got != tt.want {
				t.Errorf("Opts.StopQuestionsPane = %v, want %v (agent %q)", got, tt.want, captured[0].Agent)
			}
			if !captured[0].Unattended {
				t.Errorf("Opts.Unattended = false, want true: no dispatched launch may drop the CENCI_ATTENDED=0 pin; got %+v", captured[0])
			}
			if tt.agent == "codex" && captured[0].Agent != "codex" {
				t.Errorf("Opts.Agent = %q, want codex: the fixture did not reach a Codex launch", captured[0].Agent)
			}
		})
	}
}
