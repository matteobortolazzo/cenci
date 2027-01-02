package setupdefaults

import (
	"encoding/json"
	"fmt"
)

// WorkflowAgents is the host-wide routing table. An absent key inherits
// the normal client selection. Explicit stage settings always win.
type WorkflowAgents map[string]string

func (a WorkflowAgents) Validate() error {
	for key, agent := range a {
		switch key {
		case "refine", "plan", "implement", "babysit":
		default:
			return fmt.Errorf("unknown workflowAgents key %q", key)
		}
		if !ValidAgent(agent) {
			return fmt.Errorf("workflowAgents.%s must be claude or codex", key)
		}
	}
	return nil
}

func (a *WorkflowAgents) UnmarshalJSON(data []byte) error {
	var entries map[string]string
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return fmt.Errorf("workflowAgents must be an object of agent names")
	}
	*a = entries
	return a.Validate()
}

func (a WorkflowAgents) ApplyStages(plan, implement *json.RawMessage) {
	if len(*plan) == 0 && a["plan"] != "" {
		*plan, _ = json.Marshal(a["plan"])
	}
	if len(*implement) == 0 && a["implement"] != "" {
		*implement, _ = json.Marshal(a["implement"])
	}
}
