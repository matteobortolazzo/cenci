package dispatch

import "github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"

// PassModes resolves both profiles. Restrictions in the default machine profile
// remain in force when dispatch is run with --config. Both profiles must
// permit a pickup, and an explicitly selected client is binding.
func PassModes(cfg Config) localmode.Index {
	modes := configuredModes(cfg)
	hostPath := defaultFleetConfigPathFn()
	if cfg.Path == "" || samePath(cfg.Path, hostPath) {
		return modes
	}
	host, err := localmode.Load(hostPath)
	for repo, selected := range modes {
		if err != nil {
			modes[repo] = localmode.Policy{Mode: localmode.Off, Invalid: "local mode config unreadable"}
			continue
		}
		modes[repo] = restrictMode(selected, host.For(repo))
	}
	return modes
}

// A legacy profile leaves explicit choices in the other profile intact.
func restrictMode(selected, machine localmode.Policy) localmode.Policy {
	switch {
	case selected.WorkHold() != "":
		return selected
	case machine.WorkHold() != "":
		return machine
	case selected.Mode == localmode.PROnly:
		return selected
	case machine.Mode == localmode.PROnly:
		return machine
	case machine.Mode == localmode.EligibleAutomerge:
		return machine
	case selected.Mode == localmode.Legacy && selected.Agent == "":
		return machine
	default:
		return selected
	}
}

// A pass may spend time collecting tickets after reading its config. Re-read
// restrictions when admitting the worker, ahead of any claim or launch.
func admissionModeHold(path, repo string, observed localmode.Policy) string {
	if path == "" {
		return ""
	}
	current := localmode.Read(path, repo)
	host := defaultFleetConfigPathFn()
	if !samePath(path, host) {
		current = restrictMode(current, localmode.Read(host, repo))
	}
	if hold := current.WorkHold(); hold != "" {
		return hold
	}
	if current != observed {
		return "local mode changed"
	}
	return ""
}
