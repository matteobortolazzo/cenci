package dispatch

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

func TestGlobalWorkflowAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{"workflowAgents":{"plan":"codex","implement":"claude"},"dispatch":{"repos":[{"repo":"org/a"},{"repo":"org/b","planAgent":"claude"}]}}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{"org/a": "codex", "org/b": "claude"} {
		for _, mode := range []localmode.Policy{configuredModes(cfg).For(repo), localmode.Read(path, repo)} {
			if mode.PlanAgent != want || mode.ImplementAgent != "claude" {
				t.Errorf("%s: %+v", repo, mode)
			}
		}
	}
}

func TestSetWorkflowAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	initial := `{"dispatch":{"repos":[{"repo":"org/a"}]},"workflowAgents":{"implement":"claude"}}`
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SetWorkflowAgents(path, setupdefaults.WorkflowAgents{"plan": "typo"}); err == nil {
		t.Fatal("invalid agent accepted")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != initial {
		t.Fatal("failed update changed configuration")
	}
	if err := SetWorkflowAgents(path, setupdefaults.WorkflowAgents{"plan": "codex"}); err != nil {
		t.Fatal(err)
	}
	if got := localmode.Read(path, "org/a"); got.PlanAgent != "codex" || got.ImplementAgent != "claude" {
		t.Fatalf("lost settings: %+v", got)
	}
	if err := SetWorkflowAgents(path, setupdefaults.WorkflowAgents{"plan": "inherit"}); err != nil {
		t.Fatal(err)
	}
	if got := localmode.Read(path, "org/a"); got.PlanAgent != "" || got.ImplementAgent != "claude" {
		t.Fatalf("inherit: %+v", got)
	}
}
