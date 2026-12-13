package babysit

import "fmt"

// mergeRepairAgent is the one agent merge-repair launches with, whatever the
// supervisor was armed with and whatever a dispatch.repos[] enrollment's
// agent, planAgent or implementAgent say (#1738).
const mergeRepairAgent = "claude"

// ArmWorkflows lists the built-in workflows an agent must have before babysit
// may arm supervision with it (#1215). merge-repair is excluded: it is pinned to
// Claude regardless of the arming or repo agent. babysit-review (#1472) is the
// finite review worker the supervisor launches in place of the interactive
// address-review, which it no longer launches and so no longer requires.
var ArmWorkflows = []string{"babysit-attention", "babysit-review", "ci-repair"}

// CapabilityRefusal returns the reason agent may not arm babysit, or "" when
// it may. The reason names the first workflow in ArmWorkflows the agent lacks.
// The predicate is injected because this package cannot import internal/run
// (import cycle through internal/daemon); a nil predicate counts as no
// capability, so the default refuses.
func CapabilityRefusal(agent string, has func(agent, workflow string) bool) string {
	for _, workflow := range ArmWorkflows {
		if has == nil || !has(agent, workflow) {
			return fmt.Sprintf("agent %q has no built-in %q workflow", agent, workflow)
		}
	}
	return ""
}

// workflowCapability is the injected (agent, workflow) predicate the supervisor
// consults before it admits a merge-repair (#1738). It is nil until
// SetWorkflowCapability installs one, and nil counts as no capability, so a
// tick that no caller wired holds instead of launching. The one production
// installer is runBabysit, which every in-process tick runs under.
var workflowCapability func(agent, workflow string) bool

// SetWorkflowCapability installs has as the predicate InstalledMergeRepairRefusal
// reads and returns a func that restores the previous one.
func SetWorkflowCapability(has func(agent, workflow string) bool) (restore func()) {
	prev := workflowCapability
	workflowCapability = has
	return func() { workflowCapability = prev }
}

// MergeRepairRefusal returns the reason merge-repair cannot launch, or "" when
// has reports (claude, merge-repair) present. Like CapabilityRefusal, a nil
// predicate counts as no capability.
func MergeRepairRefusal(has func(agent, workflow string) bool) string {
	if has == nil || !has(mergeRepairAgent, "merge-repair") {
		return fmt.Sprintf("agent %q has no built-in %q workflow", mergeRepairAgent, "merge-repair")
	}
	return ""
}

// InstalledMergeRepairRefusal is MergeRepairRefusal over the installed predicate.
func InstalledMergeRepairRefusal() string {
	return MergeRepairRefusal(workflowCapability)
}
