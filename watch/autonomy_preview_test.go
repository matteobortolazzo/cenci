package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
)

func setupLoopArgs() []string {
	return []string{"--yes", "--mode", "pr-only", "--agent", "claude", "--capacity", "1"}
}

// A user who paused the loop for a legacy repo must not have it resumed as a
// side effect of configuring another repo, even with --yes.
func TestSetupWithholdsLoopSwitchThatWouldResumeOtherRepos(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	before := `{"dispatch":{"loopEnabled":false,"repos":[{"repo":"other/legacy","dir":"/other","session":"work"}]}}`
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := setupFixture(path, &out)
	if code := h.setup(setupLoopArgs()); code != 0 {
		t.Fatalf("setup: %d %s", code, &out)
	}
	for _, want := range []string{"other/legacy", "cenci dispatch loop on", "not ready (dispatch loop off)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q: %s", want, &out)
		}
	}
	if strings.Contains(out.String(), "dispatch.loopEnabled = true") {
		t.Errorf("preview or result claims the loop was enabled: %s", &out)
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LoopEnabled {
		t.Fatal("setup resumed the dispatch loop for another enrolled repo")
	}
	if len(cfg.Repos) != 2 || string(cfg.Repos[1].Mode) != `"pr-only"` {
		t.Fatalf("local choices were not applied: %+v", cfg.Repos)
	}
}

func TestSetupEnablesLoopWhenNoOtherRepoWouldResume(t *testing.T) {
	cases := map[string]string{
		"no other enrollment":      `{"dispatch":{"loopEnabled":false}}`,
		"other repo mode off":      `{"dispatch":{"loopEnabled":false,"repos":[{"repo":"other/paused","dir":"/other","session":"work","mode":"off"}]}}`,
		"other repo codex handoff": `{"dispatch":{"loopEnabled":false,"repos":[{"repo":"other/codex","dir":"/other","session":"work","mode":"pr-only","agent":"codex"}]}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			h := setupFixture(path, &out)
			if code := h.setup(setupLoopArgs()); code != 0 {
				t.Fatalf("setup: %d %s", code, &out)
			}
			cfg, err := dispatch.LoadConfig(path)
			if err != nil || !cfg.LoopEnabled {
				t.Fatalf("loop not enabled: %+v %v\n%s", cfg.LoopEnabled, err, &out)
			}
			if strings.Contains(out.String(), "cenci dispatch loop on") {
				t.Errorf("withheld note shown although nothing was withheld: %s", &out)
			}
		})
	}
}

// With the loop already on, other repos are already dispatching: nothing to
// withhold and nothing to report.
func TestSetupLeavesRunningLoopAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	before := `{"dispatch":{"loopEnabled":true,"daemonInterval":"5m","repos":[{"repo":"other/legacy","dir":"/other","session":"work"}]}}`
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	h := setupFixture(path, &out)
	if code := h.setup(setupLoopArgs()); code != 0 {
		t.Fatalf("setup: %d %s", code, &out)
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil || !cfg.LoopEnabled {
		t.Fatalf("loop switched off: %+v %v", cfg.LoopEnabled, err)
	}
	if strings.Contains(out.String(), "cenci dispatch loop on") {
		t.Errorf("unexpected withheld note: %s", &out)
	}
}
