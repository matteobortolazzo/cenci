// Package run implements the `cenci run` launcher: it spawns a detached
// tmux window running a coding-agent CLI for a chosen (agent, workflow) pair.
// The (agent, workflow) → command mapping is config-driven with built-in Go
// defaults, so switching Claude↔Codex is a config change, not code. The
// built-in defaults (builtinConfig) are the only source of which (agent,
// workflow) pairs are supported: a file config can add user-defined templates
// but never makes a disabled agent eligible.
package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// WorkflowTemplate is the command-line template for one (agent, workflow) pair.
// Args are appended after the agent command. The tokens {ticket} and {model}
// are substituted at build time.
type WorkflowTemplate struct {
	Args []string `json:"args"`
	// SandboxArgs, when non-empty, replaces Args only when SandboxCommand
	// replaces the host command. It has the same placeholder substitutions.
	// This lets host CLI flags follow a sandbox launcher's passthrough marker.
	SandboxArgs []string `json:"sandboxArgs,omitempty"`

	// adapter is the flow-plugin file, relative to the plugin root, that makes
	// this built-in workflow runnable in its client: skills/<wf>/SKILL.md for
	// Claude and portable skills, skills/<wf>/codex.md for a Codex workflow
	// with a native companion. It is set only by builtinConfig(). Unexported
	// on purpose: encoding/json skips it, and merge() never copies it from a
	// file, so no config can change or invent an adapter (#1237).
	adapter string

	// streamHost and streamSandbox mark a finite worker whose host or sandbox
	// argv BuildCommand wraps in `cenci format-stream [--agent codex]
	// [--sandbox] --` (#1604, #2101). They are set only by builtinConfig()
	// (printMode, execMode and the merge-repair entry). Unexported like adapter,
	// so encoding/json skips them and no config can switch the formatter on.
	// merge() clears the marker of each side whose args or sandboxArgs the file
	// overrides: a custom template is used verbatim, per side.
	streamHost, streamSandbox bool
}

// portable marks a Codex workflow whose flow skill has no codex.md companion
// and runs from its portable SKILL.md. Used only as `codexWF("<wf>").portable()`
// so the `codexWF("<name>")` call shape that
// flow/tests/dispatch-target-invocable.test.sh parses stays intact.
func (t WorkflowTemplate) portable() WorkflowTemplate {
	t.adapter = strings.TrimSuffix(t.adapter, "codex.md") + "SKILL.md"
	return t
}

// printMode makes a Claude workflow one-shot (#1455): print mode on host
// (`claude --print -- <prompt>`) and through `cenci open -- --print <prompt>`,
// the placement merge-repair already uses, so the session exits once the
// procedure reports its outcome instead of waiting at a prompt. Both sides add
// `--output-format stream-json --verbose` and carry the stream marker, so
// BuildCommand runs them under `cenci format-stream` (#1604): the window shows
// readable progress and closes once the run reports its result. Used only as
// `claudeWF("<wf>").printMode()`, keeping the parsed call shape intact.
func (t WorkflowTemplate) printMode() WorkflowTemplate {
	prompt := t.Args[len(t.Args)-1]
	t.Args = []string{"--print", "--output-format", "stream-json", "--verbose", "--", prompt}
	t.SandboxArgs = []string{"--", "--print", "--output-format", "stream-json", "--verbose", prompt}
	t.streamHost, t.streamSandbox = true, true
	return t
}

// execMode makes a Codex workflow one-shot (#1455): `codex exec --json <prompt>`
// on host and `cenci open --agent codex -- exec --json <prompt>` in the sandbox,
// where the launcher places its agent flags after the leading `exec`. Both sides
// carry the stream marker, so BuildCommand runs them under `cenci format-stream
// --agent codex` (#2101), which renders the events and reports the run's status.
// Used only as `codexWF("<wf>").execMode()`, keeping the parsed call shape
// intact.
func (t WorkflowTemplate) execMode() WorkflowTemplate {
	prompt := t.Args[len(t.Args)-1]
	t.Args = []string{"exec", "--json", prompt}
	t.SandboxArgs = []string{"--agent", "codex", "--", "exec", "--json", prompt}
	t.streamHost, t.streamSandbox = true, true
	return t
}

// AgentConfig describes how to launch one agent CLI.
type AgentConfig struct {
	// Command is the host executable, e.g. "claude". Multi-token commands
	// (e.g. "cenci open") are split on whitespace at build time.
	Command string `json:"command"`
	// SandboxCommand replaces Command when the sandbox is requested, e.g.
	// "cenci open". A sandbox request against an agent without one (empty or
	// whitespace-only) fails closed instead of falling back to the host command.
	SandboxCommand string `json:"sandboxCommand"`
	// Model, when set, is injected: substituted into any {model} placeholder,
	// otherwise appended as "--model <model>" (after a leading `exec` on a host
	// Codex launch, #1455). A specific model value is never
	// hardcoded in the built-ins — it is purely a config/flag concern.
	Model string `json:"model"`
	// Workflows maps a workflow name (refine/implement/...) to its template.
	Workflows map[string]WorkflowTemplate `json:"workflows"`
}

// FileConfig is the on-disk config.json schema and the shape of the built-in
// defaults. An optional file is merged over the built-ins.
type FileConfig struct {
	WorkflowAgents setupdefaults.WorkflowAgents `json:"workflowAgents"`
	// DefaultAgent is used when neither --agent nor a workflow selection applies.
	DefaultAgent string `json:"defaultAgent"`
	// Sandbox sets the default sandbox choice when --sandbox/--no-sandbox are
	// not passed. Nil means the sandbox is on (#98); false is the explicit
	// host opt-out.
	Sandbox *bool `json:"sandbox"`
	// RemoteControl is the host's default for requesting Claude Remote Control per
	// workflow (#1703, #1704); absent or false means off. Only `cenci run` reads it,
	// through Opts.UseConfigRemoteControl, and only for refine (Refine) and implement
	// (Implement), each by its own key: dispatch and babysit never do.
	RemoteControl RemoteControlConfig `json:"remoteControl"`
	// Agents maps an agent name to its launch config.
	Agents map[string]AgentConfig `json:"agents"`

	// path is the resolved config file location recorded by Load, even when
	// the file does not exist. It is empty for a bare builtinConfig(). Error
	// text and template provenance name it as the place to edit.
	path string
}

// RemoteControlConfig is the top-level `remoteControl` object of the run config:
// one optional bool per workflow. A nil field is absent, which means off.
type RemoteControlConfig struct {
	Refine    *bool `json:"refine"`
	Implement *bool `json:"implement"`
}

// Sentinels for the pre-spawn failure classes BuildCommand and Run report
// (the first three come from BuildCommand; ErrAdapterUnavailable,
// ErrRemoteControlUnsupported and ErrRemoteControlRequired from Run).
// Callers (dispatch, babysit) detect them with errors.Is; none of them ever
// wraps ErrWindowSpawned because nothing has been spawned yet.
var (
	// ErrAgentDisabled marks a launch of a built-in-disabled agent.
	ErrAgentDisabled = errors.New("agent disabled")
	// ErrMissingTemplate marks an unknown agent or an agent without the
	// requested workflow template.
	ErrMissingTemplate = errors.New("missing launch template")
	// ErrSandboxUnavailable marks a sandbox request the agent cannot satisfy
	// because it has no usable sandboxCommand.
	ErrSandboxUnavailable = errors.New("sandbox unavailable")
	// ErrAdapterUnavailable marks a host (sandbox off) Codex launch of a
	// built-in workflow refused before spawn because the installed cenci@cenci
	// Codex plugin is missing, disabled, lacks the workflow's declared adapter,
	// or the probe could not tell (#1237). It is raised by Run, not
	// BuildCommand (which stays a pure resolver), and never wraps
	// ErrWindowSpawned.
	ErrAdapterUnavailable = errors.New("codex adapter unavailable")
	// ErrRemoteControlUnsupported marks a `--remote-control` launch whose
	// combination is not supported: unattended, host, a non-Claude agent, a
	// workflow other than refine or implement, a ticket that does not lead with a
	// number, a file-overridden template of the launched workflow or sandbox
	// command, or an inherited CENCI_ATTENDED other than 1 (#1645, #1704). It is
	// raised by Run before anything is resolved or spawned, `cenci run` exits 2 on
	// it, and it never wraps ErrWindowSpawned.
	ErrRemoteControlUnsupported = errors.New("--remote-control is not supported")
	// ErrRemoteControlRequired marks a launch that must report a tracked run
	// (Opts.RequireRemoteControl, `cenci run --json`) but has none: on Herdr Core an
	// untracked launch or a workflow other than refine and implement (#1743); on tmux
	// a launch that requested no Remote Control or whose config request is
	// ineligible (#1703). It is raised by Run before anything is spawned or
	// reserved, `cenci run` exits 2 on it, and it never wraps ErrWindowSpawned. The
	// name predates #1743.
	ErrRemoteControlRequired = errors.New("--json needs a tracked run")
)

// DisabledAgent reports whether launches of agent are refused and why. It
// delegates to sandbox.AgentDisabledReason, the one shared disable mechanism, so
// there is no second table. The answer is built-in Go only, never JSON-backed,
// and BuildCommand checks it before any template lookup, so no file config can
// re-enable an agent. The reason never suggests that editing a config file
// bypasses the disable.
func DisabledAgent(agent string) (reason string, disabled bool) {
	reason = sandbox.AgentDisabledReason(agent)
	return reason, reason != ""
}

// disabledError carries the shared disable reason verbatim as its message and
// matches ErrAgentDisabled through errors.Is.
type disabledError struct{ reason string }

func (e disabledError) Error() string { return e.reason }
func (e disabledError) Unwrap() error { return ErrAgentDisabled }

// checkAgentEnabled returns a disabledError for a disabled agent, else nil.
func checkAgentEnabled(agent string) error {
	if reason, disabled := DisabledAgent(agent); disabled {
		return disabledError{reason: reason}
	}
	return nil
}

// Capability is one built-in (agent, workflow) pair.
type Capability struct{ Agent, Workflow string }

// BuiltinCapabilities lists every (agent, workflow) pair of builtinConfig()
// whose agent is not disabled, sorted by agent then workflow. It is derived
// from the built-in templates, so there is no second workflow list to drift.
func BuiltinCapabilities() []Capability {
	cfg := builtinConfig()
	var caps []Capability
	for _, agent := range slices.Sorted(maps.Keys(cfg.Agents)) {
		if _, disabled := DisabledAgent(agent); disabled {
			continue
		}
		for _, wf := range slices.Sorted(maps.Keys(cfg.Agents[agent].Workflows)) {
			caps = append(caps, Capability{Agent: agent, Workflow: wf})
		}
	}
	return caps
}

// Adapter returns the flow-plugin file this capability declares (see
// WorkflowTemplate.adapter), or "" for a pair that is not a built-in capability.
func (c Capability) Adapter() string {
	adapter, _ := BuiltinAdapter(c.Agent, c.Workflow)
	return adapter
}

// BuiltinAdapter returns the adapter declared by the built-in capability
// (agent, workflow). ok is false for a disabled agent, an unknown pair, or a
// user-defined workflow; file config never changes the answer.
func BuiltinAdapter(agent, workflow string) (adapter string, ok bool) {
	if !BuiltinCapability(agent, workflow) {
		return "", false
	}
	adapter = builtinConfig().Agents[agent].Workflows[workflow].adapter
	return adapter, adapter != ""
}

// BuiltinCapability reports whether (agent, workflow) is a built-in template of
// an enabled agent. File config never changes the answer.
func BuiltinCapability(agent, workflow string) bool {
	if _, disabled := DisabledAgent(agent); disabled {
		return false
	}
	_, ok := builtinConfig().Agents[agent].Workflows[workflow]
	return ok
}

// TemplateProvenance labels where the (agent, workflow) template comes from:
// "built-in" when the pair is a built-in capability (even if the file
// overrides its args or command), otherwise "user-defined (<config path>)".
func (fc FileConfig) TemplateProvenance(agent, workflow string) string {
	if BuiltinCapability(agent, workflow) {
		return "built-in"
	}
	return "user-defined (" + fc.configRef() + ")"
}

// requested reports whether the host config asks for Remote Control on workflow
// wf: remoteControl.refine for refine, remoteControl.implement for implement (#1704),
// and never for any other workflow. Absent or false is off.
func (c RemoteControlConfig) requested(wf string) bool {
	switch wf {
	case refinerun.WorkflowRefine:
		return c.Refine != nil && *c.Refine
	case refinerun.WorkflowImplement:
		return c.Implement != nil && *c.Implement
	}
	return false
}

// builtinClaudeWorkflow reports whether the config still launches Claude's wf
// workflow (refine or implement) exactly as the built-in does: the same wf args
// and sandboxArgs and the same trimmed sandboxCommand, compared by value after the
// file was merged (#1645, #1704). A file that sets only the host command or the
// model changes neither, so it is not an override: the host command is unused in
// the sandbox and the model rides through `cenci open`. TemplateProvenance cannot
// tell, because it reports "built-in" even when the file overrides args. Another
// workflow's override does not count: each workflow checks its own template.
func (fc FileConfig) builtinClaudeWorkflow(wf string) bool {
	builtin := builtinConfig().Agents["claude"]
	got := fc.Agents["claude"]
	return slices.Equal(got.Workflows[wf].Args, builtin.Workflows[wf].Args) &&
		slices.Equal(got.Workflows[wf].SandboxArgs, builtin.Workflows[wf].SandboxArgs) &&
		fc.builtinSandboxCommand("claude")
}

// builtinSandboxCommand reports whether the config still launches agent's sandbox
// with the built-in sandboxCommand (compared trimmed, after the file was merged), the
// command whose container `launcher.ComputeScope` names. A custom command may start
// anything, so a run through it cannot be tracked by that container (#1800). An agent
// with no built-in sandbox command, such as a user-defined one, never matches.
func (fc FileConfig) builtinSandboxCommand(agent string) bool {
	builtin := strings.TrimSpace(builtinConfig().Agents[agent].SandboxCommand)
	return builtin != "" && strings.TrimSpace(fc.Agents[agent].SandboxCommand) == builtin
}

// insertRemoteControl returns argv with Claude's native `--remote-control=<name>`
// as one element right after the first `--`, which is where `cenci open` starts
// forwarding verbatim to the agent and so before the prompt (#1645). The `=` form
// keeps the name from ever being read as the prompt, or the prompt as the name.
func insertRemoteControl(argv []string, name string) ([]string, error) {
	i := slices.Index(argv, "--")
	if i < 0 {
		return nil, errors.New("--remote-control: the launch command has no `--` to insert the session name after")
	}
	return slices.Insert(slices.Clone(argv), i+1, "--remote-control="+name), nil
}

// configRef names the config file for error text and provenance.
func (fc FileConfig) configRef() string {
	if fc.path == "" {
		return "the config file"
	}
	return fc.path
}

// CapabilityTableMarkdown renders the README capability table from
// BuiltinCapabilities(): one row per workflow, one column per enabled agent,
// a sandbox command row, and one line per disabled agent with its reason.
func CapabilityTableMarkdown() string {
	cfg := builtinConfig()
	var agents []string
	supports := map[Capability]bool{}
	workflowSet := map[string]bool{}
	for _, c := range BuiltinCapabilities() {
		if len(agents) == 0 || agents[len(agents)-1] != c.Agent {
			agents = append(agents, c.Agent)
		}
		supports[c] = true
		workflowSet[c.Workflow] = true
	}
	workflows := slices.Sorted(maps.Keys(workflowSet))

	var b strings.Builder
	b.WriteString("| Workflow | " + strings.Join(agents, " | ") + " |\n")
	b.WriteString("|---|" + strings.Repeat("---|", len(agents)) + "\n")
	for _, wf := range workflows {
		b.WriteString("| `" + wf + "` |")
		for _, agent := range agents {
			cell := "—"
			if supports[Capability{Agent: agent, Workflow: wf}] {
				cell = "yes"
			}
			b.WriteString(" " + cell + " |")
		}
		b.WriteString("\n")
	}
	b.WriteString("| sandbox command |")
	for _, agent := range agents {
		b.WriteString(" `" + strings.TrimSpace(cfg.Agents[agent].SandboxCommand) + "` |")
	}
	b.WriteString("\n")
	for _, agent := range slices.Sorted(maps.Keys(cfg.Agents)) {
		if reason, disabled := DisabledAgent(agent); disabled {
			b.WriteString("\n`" + agent + "`: " + reason + "\n")
		}
	}
	return b.String()
}

// builtinConfig returns the zero-config defaults and the only source of the
// supported (agent, workflow) pairs: the claude and codex workflows calling the
// matching cenci skill, with `cenci open` as their sandbox command. Claude's
// sandbox launch is `cenci open -- <prompt>`; Codex's is `cenci open --agent
// codex -- <prompt>` (its SandboxArgs), since `cenci open` defaults to Claude.
// ci-repair and babysit-review (printMode/execMode) and merge-repair are the
// one-shot exceptions: Claude print mode and `codex exec`, which exit once the
// procedure ends. All of them stream JSON through `cenci format-stream` (#1604,
// #2101, see printMode and execMode).
// Fresh maps are constructed on each call so callers may mutate the result freely.
func builtinConfig() FileConfig {
	claudeWF := func(wf string) WorkflowTemplate {
		return WorkflowTemplate{
			Args:    []string{"--", "/cenci:" + wf + " {ticket}"},
			adapter: "skills/" + wf + "/SKILL.md",
		}
	}
	// A Codex sandbox launch must name its agent: `cenci open` reads a leading
	// non-flag word as a shortcut and otherwise defaults to Claude, so the
	// prompt rides behind `--agent codex --` as one verbatim passthrough element.
	codexWF := func(wf string) WorkflowTemplate {
		// The prompt never stages Plan mode (#1234): a planning companion checks
		// the active collaboration mode itself and asks the user for `/plan`.
		prompt := "$cenci:" + wf + " {ticket}"
		return WorkflowTemplate{
			Args:        []string{prompt},
			SandboxArgs: []string{"--agent", "codex", "--", prompt},
			adapter:     "skills/" + wf + "/codex.md",
		}
	}
	return FileConfig{
		DefaultAgent: setupdefaults.DefaultAgent,
		Agents: map[string]AgentConfig{
			"claude": {
				Command:        "claude",
				SandboxCommand: "cenci open",
				Workflows: map[string]WorkflowTemplate{
					"refine":            claudeWF("refine"),
					"implement":         claudeWF("implement"),
					"address-review":    claudeWF("address-review"),
					"babysit":           claudeWF("babysit"),
					"babysit-attention": claudeWF("babysit-attention"),
					// CI repair is a finite worker (#1455): babysit reads a live
					// `<PR>-ci-repair` pane as a repair still executing.
					"ci-repair": claudeWF("ci-repair").printMode(),
					// The supervisor's review worker (#1472): the address-review
					// skill in print mode, so it exits after posting its receipt.
					// The key (not the skill) names the `<PR>-babysit-review`
					// window. It stays under the address-review skill because
					// flow requires skills/<name>/codex.md for every codexWF target.
					"babysit-review": claudeWF("address-review").printMode(),
					// Babysit selects Claude Opus explicitly for conflict repair,
					// regardless of the client that originally armed supervision.
					"merge-repair": {
						Args:          []string{"--print", "--output-format", "stream-json", "--verbose", "--", "/cenci:merge-repair {ticket}"},
						SandboxArgs:   []string{"--", "--print", "--output-format", "stream-json", "--verbose", "/cenci:merge-repair {ticket}"},
						adapter:       "skills/merge-repair/SKILL.md",
						streamHost:    true,
						streamSandbox: true,
					},
				},
			},
			"codex": {
				Command:        "codex",
				SandboxCommand: "cenci open",
				Workflows: map[string]WorkflowTemplate{
					"configure": codexWF("configure"), "refine": codexWF("refine"),
					"implement": codexWF("implement"),
					"review":    codexWF("review"), "address-review": codexWF("address-review"),
					"refactor": codexWF("refactor"), "sync": codexWF("sync"),
					"maintain": codexWF("maintain"),
					// Babysit has no codex.md: it runs from its portable SKILL.md.
					// CI repair is a finite `codex exec` worker (#1455).
					"babysit": codexWF("babysit").portable(), "babysit-attention": codexWF("babysit-attention"), "ci-repair": codexWF("ci-repair").execMode(),
					// Finite `codex exec` review worker (#1472), see the claude entry.
					"babysit-review": codexWF("address-review").execMode(),
				},
			},
			// OpenCode is disabled (see DisabledAgent). The entry keeps its
			// executable as the hook for re-enablement (#1222) but ships no
			// workflows, so it has no capability.
			"opencode": {Command: "opencode"},
		},
	}
}

// Load returns the built-in config with an optional JSON file merged over it.
// A missing file is not an error (the built-ins stand alone). When path is
// empty the default location is used: $XDG_CONFIG_HOME/cenci/config.json,
// falling back to ~/.config/cenci/config.json.
func Load(path string) (FileConfig, error) {
	base := builtinConfig()
	if path == "" {
		path = defaultConfigPath()
	}
	if path == "" {
		return base, nil
	}
	base.path = path
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return base, nil
		}
		return base, fmt.Errorf("reading config %s: %w", path, err)
	}
	var fromFile FileConfig
	if err := json.Unmarshal(data, &fromFile); err != nil {
		return base, fmt.Errorf("parsing config %s: %w", path, err)
	}
	return merge(base, fromFile), nil
}

// DefaultConfigPath returns the default config.json location, or "" if no home
// is known. It is a thin exported wrapper over defaultConfigPath so sibling
// packages (e.g. dispatch) resolve the same path in one place.
func DefaultConfigPath() string { return defaultConfigPath() }

// defaultConfigPath resolves the XDG config path, or "" if no home is known.
func defaultConfigPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "cenci", "config.json")
}

// merge overlays over onto base: scalar fields override when set, agents and
// their workflows are merged key-by-key (file entries add or override).
func merge(base, over FileConfig) FileConfig {
	base.WorkflowAgents = over.WorkflowAgents
	if over.DefaultAgent != "" {
		base.DefaultAgent = over.DefaultAgent
	}
	if over.Sandbox != nil {
		base.Sandbox = over.Sandbox
	}
	if over.RemoteControl.Refine != nil {
		base.RemoteControl.Refine = over.RemoteControl.Refine
	}
	if over.RemoteControl.Implement != nil {
		base.RemoteControl.Implement = over.RemoteControl.Implement
	}
	if base.Agents == nil {
		base.Agents = map[string]AgentConfig{}
	}
	for name, oa := range over.Agents {
		ba, ok := base.Agents[name]
		if !ok {
			base.Agents[name] = oa
			continue
		}
		if oa.Command != "" {
			ba.Command = oa.Command
		}
		if oa.SandboxCommand != "" {
			ba.SandboxCommand = oa.SandboxCommand
		}
		if oa.Model != "" {
			ba.Model = oa.Model
		}
		if ba.Workflows == nil {
			ba.Workflows = map[string]WorkflowTemplate{}
		}
		// Merge per field, not whole-struct replacement: a file entry that
		// overrides only Args (a common partial override) must not silently
		// drop other built-in fields. Args and SandboxArgs each override
		// when non-empty; an explicit empty array is treated as unset and
		// does not clear the corresponding built-in arguments. An overridden
		// side also loses its formatter marker (#1604): the file's args run
		// verbatim there, while the other side keeps its built-in argv.
		for wf, wt := range oa.Workflows {
			existing := ba.Workflows[wf]
			if len(wt.Args) > 0 {
				existing.Args = wt.Args
				existing.streamHost = false
			}
			if len(wt.SandboxArgs) > 0 {
				existing.SandboxArgs = wt.SandboxArgs
				existing.streamSandbox = false
			}
			ba.Workflows[wf] = existing
		}
		base.Agents[name] = ba
	}
	return base
}

// BuildCommand resolves the full argv for (agent, workflow). It refuses, before
// anything is spawned, in this order: a disabled agent (ErrAgentDisabled), an
// unknown agent or missing workflow template (ErrMissingTemplate), a sandbox
// request the agent has no usable sandboxCommand for (ErrSandboxUnavailable --
// it never falls back to the host command), and an empty command. When sandbox
// is true, the agent's sandboxCommand replaces the host command. model
// overrides the agent's configured model when non-empty. A built-in finite
// worker (see WorkflowTemplate.streamHost) comes back wrapped in
// `cenci format-stream [--agent codex] [--sandbox] --` after the model is
// injected, so --model stays after the agent command (#1604, #2101).
func (fc FileConfig) BuildCommand(agent, workflow, ticket, model string, sandbox bool) ([]string, error) {
	if err := checkAgentEnabled(agent); err != nil {
		return nil, err
	}
	ac, ok := fc.Agents[agent]
	tmpl, hasTemplate := ac.Workflows[workflow]
	if !ok || !hasTemplate {
		return nil, fc.missingTemplateError(agent, workflow, ok)
	}

	cmd := ac.Command
	args := tmpl.Args
	stream := tmpl.streamHost
	if sandbox {
		stream = tmpl.streamSandbox
		sandboxCmd := strings.TrimSpace(ac.SandboxCommand)
		if sandboxCmd == "" {
			return nil, fmt.Errorf("%w: agent %q has no agents.%s.sandboxCommand in %s; "+
				"configure agents.%s.sandboxCommand there, or opt out of the sandbox with --no-sandbox "+
				`or "sandbox": false`,
				ErrSandboxUnavailable, agent, agent, fc.configRef(), agent)
		}
		cmd = sandboxCmd
		if len(tmpl.SandboxArgs) > 0 {
			args = tmpl.SandboxArgs
		}
	}
	if strings.TrimSpace(cmd) == "" {
		return nil, fmt.Errorf("agent %q has no command configured", agent)
	}

	if model == "" {
		model = ac.Model
	}

	usedModelPlaceholder := false
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if strings.Contains(a, "{model}") {
			usedModelPlaceholder = true
		}
		a = strings.ReplaceAll(a, "{ticket}", ticket)
		a = strings.ReplaceAll(a, "{model}", model)
		rest = append(rest, a)
	}

	// The resolved command may be multi-token ("cenci open"): split it into
	// separate argv entries so the shell join downstream never quotes it into
	// a single nonexistent program word.
	argv := strings.Fields(cmd)
	if model != "" && !usedModelPlaceholder {
		// A host `codex exec` launch takes the model after `exec` (#1455), the
		// position the sandbox launcher also uses; `cenci open` places it itself.
		if agent == "codex" && !sandbox && len(rest) > 0 && rest[0] == "exec" {
			argv = append(argv, "exec", "--model", model)
			rest = rest[1:]
		} else {
			argv = append(argv, "--model", model)
		}
	}
	argv = append(argv, rest...)
	if stream {
		prefix := []string{"cenci", "format-stream"}
		if agent == setupdefaults.AgentCodex {
			// The formatter reads a Claude stream unless told otherwise.
			prefix = append(prefix, "--agent", agent)
		}
		if sandbox {
			prefix = append(prefix, "--sandbox")
		}
		prefix = append(prefix, "--")
		argv = append(prefix, argv...)
	}
	return argv, nil
}

// missingTemplateError reports an unknown agent (knownAgent false) or a known
// agent without the workflow, naming the agent, the workflow and the remedy.
// Disabled agents are left out of the hint so it never advertises them.
func (fc FileConfig) missingTemplateError(agent, workflow string, knownAgent bool) error {
	remedy := fmt.Sprintf("define agents.%s.workflows.%s in %s", agent, workflow, fc.configRef())
	if !knownAgent {
		var names []string
		for _, name := range slices.Sorted(maps.Keys(fc.Agents)) {
			if _, disabled := DisabledAgent(name); !disabled {
				names = append(names, name)
			}
		}
		return fmt.Errorf("%w: no %q template for unknown agent %q (configured agents: %s); %s",
			ErrMissingTemplate, workflow, agent, strings.Join(names, ", "), remedy)
	}
	return fmt.Errorf("%w: agent %q has no %q workflow template (available: %s); %s",
		ErrMissingTemplate, agent, workflow,
		strings.Join(slices.Sorted(maps.Keys(fc.Agents[agent].Workflows)), ", "), remedy)
}
