package dispatch

import (
	"encoding/json"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// SetWorkflowAgents updates only the named workflow defaults, using the
// same stale-write protection as enrollment and fleet settings.
func SetWorkflowAgents(path string, changes setupdefaults.WorkflowAgents) error {
	path, err := resolveConfigPath(path)
	if err != nil {
		return err
	}
	top, before, err := editRawConfig(path)
	if err != nil {
		return err
	}
	agents := setupdefaults.WorkflowAgents{}
	if raw, ok := top["workflowAgents"]; ok {
		if err := json.Unmarshal(raw, &agents); err != nil {
			return err
		}
	}
	for workflow, agent := range changes {
		if agent == setupdefaults.AgentInherit {
			delete(agents, workflow)
		} else {
			agents[workflow] = agent
		}
	}
	if err := agents.Validate(); err != nil {
		return err
	}
	if len(agents) == 0 {
		delete(top, "workflowAgents")
	} else {
		top["workflowAgents"], _ = json.Marshal(agents)
	}
	return commitConfig(path, top, before, true)
}
