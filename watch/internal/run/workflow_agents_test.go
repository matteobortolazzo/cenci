package run

import (
	"os"
	"strings"
	"testing"
)

func TestGlobalWorkflowAgents(t *testing.T) {
	opts := noConfigOpts(t)
	if err := os.WriteFile(opts.ConfigPath, []byte(`{"defaultAgent":"codex","workflowAgents":{"refine":"codex","implement":"claude","babysit":"claude"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ workflow, explicit, want string }{
		{"refine", "", "codex"}, {"implement", "", "claude"}, {"babysit", "", "claude"},
		{"refine", "claude", "claude"}, {"review", "", "codex"},
	} {
		var out strings.Builder
		opts.Workflow, opts.Agent, opts.Ticket = tc.workflow, tc.explicit, "42"
		opts.DryRun, opts.Out, opts.Backend = true, &out, "herdr"
		if err := Run(opts, &mockCtrl{}); err != nil || !strings.Contains(out.String(), "cenci.agent="+tc.want) {
			t.Errorf("%+v: %v %s", tc, err, out.String())
		}
	}
}
