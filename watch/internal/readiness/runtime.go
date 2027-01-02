package readiness

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/hostrepo"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// launchesInSandbox reports whether the run config's host `sandbox` key (nil
// when unset) selects the sandbox, as run.Run decides it.
func launchesInSandbox(host *bool) bool { return setupdefaults.LaunchInSandbox(host) }

// Probe the environment run.Run would select. A missing sandbox is never
// started for a status query, and a host installation cannot vouch for it.
func (r *Report) stageRuntimeStatus(configPath string, id dispatch.RepoIdentity, stage, agent string) {
	stageReport := Report{Agent: agent}
	stageReport.runtimeStatus(configPath, id, stage)
	for _, check := range stageReport.Checks {
		check.Name = stage + " " + check.Name
		r.Checks = append(r.Checks, check)
	}
	if r.hold == "" && stageReport.hold != "" {
		r.hold = stage + ": " + stageReport.hold
	}
	r.ProbeError = r.ProbeError || stageReport.ProbeError
}

func (r *Report) runtimeStatus(configPath string, id dispatch.RepoIdentity, stage string) {
	// When one probe cannot run, preserve each dependent prerequisite in
	// both output formats and name the upstream reason.
	start := len(r.Checks)
	defer func() {
		runtimeChecks := r.Checks[start:]
		for _, name := range []string{"runtime", "client", "adapters", "hooks", "approval holds"} {
			if !slices.ContainsFunc(runtimeChecks, func(c Check) bool { return c.Name == name }) {
				detail := "client capabilities unverified"
				if len(runtimeChecks) > 0 {
					detail = runtimeChecks[len(runtimeChecks)-1].Detail
				}
				r.check(name, "unverified", "selected runtime", detail, true, false)
			}
		}
	}()
	cfg, err := run.Load(configPath)
	if err != nil {
		r.check("runtime", "failed", "user config", "runtime config unreadable", true, true)
		return
	}
	target := agentTarget{dir: id.Dir}
	where := "host"
	dir := id.Dir
	agentCfg, known := cfg.Agents[r.Agent]
	if !known || !setupdefaults.ValidAgent(r.Agent) {
		r.check("client", "unsupported", "dispatch agent", "client unavailable", true, false)
		return
	}
	if launchesInSandbox(cfg.Sandbox) {
		where = "sandbox"
		dir = "/workspace"
		if strings.TrimSpace(agentCfg.SandboxCommand) != "cenci open" {
			r.check("runtime", "unverified", "sandboxCommand", "custom sandbox launcher", true, false)
			return
		}
		rt, err := launcher.DefaultRepoRuntime(id.Dir)
		if err != nil {
			r.check("runtime", "unsupported", "sandbox launcher", "sandbox runtime or repository configuration unavailable", true, false)
			return
		}
		name := r.Agent + "-cenci-" + sandbox.Slugify(filepath.Base(id.Dir))
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		names, err := sandbox.RunningContainerNames(ctx, rt)
		if err != nil {
			r.check("runtime", "failed", rt+" ps", "sandbox inventory unreadable", true, true)
			return
		}
		if !slices.Contains(names, name) {
			r.check("runtime", "unverified", rt+" ps", "repo sandbox missing or stopped", true, false)
			return
		}
		source, err := hostrepo.ResolveContainer(ctx, rt, name, id.Repo)
		if err != nil || filepath.Clean(source) != filepath.Clean(id.Dir) {
			r.check("runtime", "unverified", "container workspace mount", "sandbox checkout not verified", true, false)
			return
		}
		target.prefix = []string{rt, "exec", "--user", "dev", "--workdir", dir, name}
	} else if strings.TrimSpace(agentCfg.Command) != r.Agent {
		r.check("runtime", "unverified", "agents.*.command", "custom host command", true, false)
		return
	}
	r.check("runtime", "ready", "run config", where, false, false)
	if !target.resolveAgent(r.Agent) {
		r.check("client", "unsupported", where, r.Agent+" not found", true, false)
		return
	}
	r.check("client", "ready", where, r.Agent+" installed", false, false)
	// No ticket ID is supplied, so both new and old worker binaries can
	// only print their usage. The authorization option identifies hold support.
	usage, usageErr := target.read("sh", "-c", `cenci pipeline 2>&1; [ "$?" -eq 2 ]`)
	if usageErr != nil || !strings.Contains(string(usage), "--authorization held|") {
		r.check("approval holds", "unverified", where+" worker cenci", "worker cenci lacks verified plan authorization", true, false)
	} else if r.Agent == setupdefaults.AgentCodex && stage == "implementation" && !strings.Contains(string(usage), "--use-authorization SHA256") {
		r.check("approval holds", "unverified", where+" worker cenci", "worker cenci lacks verified authorization by digest", true, false)
	} else {
		r.check("approval holds", "configured", where+" worker cenci", "plan authorization supported", false, false)
	}
	if r.Agent == setupdefaults.AgentCodex {
		if stage != "" {
			r.check("adapters", "unverified", "Codex session", "check the installed workflow plugin at launch", false, false)
			r.check("hooks", "unverified", "Codex session", "Codex must pass the guard canary before writes", false, false)
			r.check("unattended handoff", "unverified", "#1196", "native Codex handoff not yet verified end to end", false, false)
		} else {
			r.check("unattended handoff", "unverified", "#1196", "codex unattended handoff unverified", true, false)
		}
		return
	}
	target.claudeChecks(r, dir)
}

func requiredAdapters() []string {
	workflows := append([]string{"implement", "merge-repair"}, babysit.ArmWorkflows...)
	adapters := make([]string, 0, len(workflows))
	for _, wf := range workflows {
		adapter, _ := run.BuiltinAdapter(setupdefaults.AgentClaude, wf)
		adapters = append(adapters, adapter)
	}
	return adapters
}
