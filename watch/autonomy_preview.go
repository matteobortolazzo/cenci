package main

import (
	"fmt"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"strings"
)

// preview inspects every other enrollment before proposing either fleet-wide
// switch. An inconclusive read cannot establish that a switch is safe to enable.
func (h setupHost) preview(opts dispatch.SetupChoices) (*dispatch.SetupPlan, []string, error) {
	before, err := dispatch.PreviewSetup(h.config, opts)
	if err != nil {
		return nil, nil, err
	}
	if opts.Mode == localmode.Off {
		return before, nil, nil
	}
	cfg, err := dispatch.LoadConfig(h.config)
	if err != nil {
		return nil, nil, err
	}
	fleet, err := dispatch.QueryAutomergeEnabled(h.config)
	if err != nil && opts.Mode == localmode.EligibleAutomerge {
		return nil, nil, err
	}
	wantPlan := !cfg.PlanRefined
	wantMerge := opts.Mode == localmode.EligibleAutomerge && !fleet
	var notes, planning, merging, loopRepos []string
	current := h.policy(opts.Identity)
	if current.Error != "" {
		notes = append(notes, "prerequisite: policy unverified ("+current.Error+")")
	} else {
		for _, key := range []struct {
			name    string
			missing bool
		}{{"planning.autonomy", !current.Lean}, {"automerge", opts.Mode == localmode.EligibleAutomerge && !current.Merge}} {
			if key.missing {
				notes = append(notes, "prerequisite: repo change required ("+key.name+"): create a feature worktree, edit .cenci/config.json, then open a PR for review and merge to the default branch")
			}
		}
	}
	for _, r := range cfg.Repos {
		if strings.EqualFold(opts.Identity.Repo, r.Repo) {
			continue
		}
		mode := localmode.Parse(r.Mode, r.Agent)
		if !cfg.LoopEnabled && mode.WorkHold() == "" {
			loopRepos = append(loopRepos, r.Repo)
		}
		canPlan := wantPlan && mode.WorkHold() == ""
		canMerge := wantMerge && mode.MergeHold() == ""
		if !canPlan && !canMerge {
			continue
		}
		p := h.policy(dispatch.RepoIdentity{Repo: r.Repo, Dir: r.Dir})
		unknown := p.Error != ""
		if canPlan && (p.Lean || unknown) {
			planning = append(planning, r.Repo)
		}
		if canMerge && (p.Merge || unknown) {
			merging = append(merging, r.Repo)
		}
	}
	if !cfg.LoopEnabled {
		note := "dispatch loop: a running daemon reads the change within 60 seconds between passes"
		if len(loopRepos) != 0 {
			note += "; eligible work can also resume for " + strings.Join(loopRepos, ", ")
		}
		notes = append(notes, note)
	}
	// A live babysit supervisor can watch a repo that was never enrolled in
	// dispatch. No trusted enrolled checkout exists to rule its policy out.
	if wantMerge {
		active, err := h.activeRepos()
		if err != nil {
			merging = append(merging, "unknown (armed supervisor inventory unreadable)")
		} else {
			enrolled := map[string]bool{strings.ToLower(opts.Identity.Repo): true}
			for _, r := range cfg.Repos {
				enrolled[strings.ToLower(r.Repo)] = true
			}
			for _, name := range active {
				if !enrolled[strings.ToLower(name)] {
					merging = append(merging, name+" (armed, unenrolled)")
				}
			}
		}
	}
	opts.PlanRefined = wantPlan && len(planning) == 0
	opts.Automerge = wantMerge && len(merging) == 0
	if len(planning) > 0 {
		notes = append(notes, fmt.Sprintf("not ready (fleet planning off): may also enable %s; review and run cenci dispatch plan-refined on", strings.Join(planning, ", ")))
	}
	if len(merging) > 0 {
		notes = append(notes, fmt.Sprintf("not ready (fleet automerge off): may also enable %s; review and run cenci automerge on", strings.Join(merging, ", ")))
	}
	after, err := dispatch.PreviewSetup(h.config, opts)
	if err != nil {
		return nil, nil, err
	}
	if !before.SameConfig(after) {
		return nil, nil, fmt.Errorf("config changed during preview; rerun setup")
	}
	return after, notes, nil
}
