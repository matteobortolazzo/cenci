// Package setupdefaults derives the single recommended setup, and every
// routine default, from existing preferences or the documented defaults.
//
// It is a stdlib-only leaf package: it recommends and never writes, enrolls,
// starts a process, reads a file or touches the network. Callers pass in the
// decoded bytes and the detection facts they gathered.
package setupdefaults

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// Source says where a resolved value came from.
type Source string

const (
	SourceExisting Source = "existing"
	SourceExplicit Source = "explicit"
	SourceDetected Source = "detected"
	SourceDefault  Source = "default"
)

// Scope is the one place a key is read from.
type Scope string

const (
	ScopeRepo     Scope = "repo"
	ScopeHost     Scope = "host"
	ScopeExplicit Scope = "explicit"
)

// Disposition is the #1750 target for a control, copied from
// docs/configuration-defaults.md.
type Disposition string

const (
	DispositionKeep     Disposition = "keep"
	DispositionAdvanced Disposition = "advanced"
	DispositionDerived  Disposition = "derived"
)

// Delivery modes. internal/localmode aliases these constants, so this package
// is the one definition.
const (
	ModeLegacy            = "legacy"
	ModeOff               = "off"
	ModePROnly            = "pr-only"
	ModeEligibleAutomerge = "eligible-automerge"
)

// Agents.
const (
	AgentClaude  = "claude"
	AgentCodex   = "codex"
	AgentInherit = "inherit"
)

// The defaults the consumers (autonomy setup, localmode, dispatch, readiness,
// run) read from here instead of declaring their own.
const (
	// DefaultAgent is the client when none is recorded or given.
	DefaultAgent = AgentClaude
	// DefaultStageAgent is the plan or implement client when none is recorded:
	// the stage follows the repository client.
	DefaultStageAgent = AgentInherit
	// DefaultSandboxLaunch is whether a run launches in the sandbox when neither
	// the flag nor the host `sandbox` key says otherwise.
	DefaultSandboxLaunch = true
	// UnsetEnrollmentMode is the mode of an enrollment that records none, and of a
	// repository with no enrollment: the legacy, unrestricted profile.
	UnsetEnrollmentMode = ModeLegacy
	// DefaultPromptMode is the mode the interactive setup prompt offers when no
	// valid mode is recorded. It is off, never a mode that enables unattended
	// work, so pressing Enter cannot widen anything.
	DefaultPromptMode = ModeOff
)

// ValidMode reports whether s is a mode a setup can record.
func ValidMode(s string) bool {
	return s == ModeOff || s == ModePROnly || s == ModeEligibleAutomerge
}

// ValidAgent reports whether s names a client.
func ValidAgent(s string) bool { return s == AgentClaude || s == AgentCodex }

// ValidStageAgent reports whether s is a plan or implement client: a client, or
// inherit.
func ValidStageAgent(s string) bool { return ValidAgent(s) || s == AgentInherit }

// LaunchInSandbox reports whether a run launches in the sandbox given the host
// `sandbox` key, where nil is an unset key.
func LaunchInSandbox(host *bool) bool {
	if host == nil {
		return DefaultSandboxLaunch
	}
	return *host
}

// Terminal runtimes, the values of `cenci run --backend`.
const (
	RuntimeTmux  = "tmux"
	RuntimeHerdr = "herdr"
)

// Roles of a host for one repository.
const (
	RoleRunner   = "runner"
	RoleObserver = "observer"
)

// Host operating systems the resolver distinguishes.
const (
	OSLinux  = "linux"
	OSDarwin = "darwin"
)

// Refinement automerge values.
const (
	RefinementAutomergeOff      = "off"
	RefinementAutomergeEligible = "eligible"
)

// The two fixed requirements no setup can switch off.
const (
	TicketGrantRequired = "per-ticket automerge:ok required"
	PRChecksRequired    = "required"
)

// GrantCategory names a kind of access a setup could widen.
type GrantCategory string

const (
	GrantCloudAccess          GrantCategory = "cloud access"
	GrantPrivilegedContainers GrantCategory = "privileged containers"
	GrantSharedCredentials    GrantCategory = "shared credentials"
	GrantExternalPlugins      GrantCategory = "external plugins"
	GrantUnattendedWrites     GrantCategory = "unattended writes"
	GrantBroaderTrust         GrantCategory = "broader trust"
)

// Row is one control in the default table.
type Row struct {
	Key         string        `json:"key"`
	Scope       Scope         `json:"scope"`
	Default     string        `json:"default"`
	Disposition Disposition   `json:"disposition"`
	Prompt      string        `json:"prompt"`
	Grant       GrantCategory `json:"grant"`
}

// The two prompts of the #1750 target flow.
const (
	PromptDelivery = "Delivery choice"
	PromptAccept   = "Accept or cancel"
)

// Documented defaults, from docs/configuration-defaults.md. DefaultSession
// equals up.SessionName and DefaultHostCapacity equals capacity.DefaultMachineCap;
// the package may not import them, so resolve_test.go pins both.
const (
	DefaultSession      = "cenci"
	DefaultHostCapacity = 3
)

// defaultComponents are the plugins a sandbox installs unless told otherwise.
var defaultComponents = []string{"cenci", "cenci-watch"}

// Prompted reports whether the row is asked in the normal flow. It is derived
// from the disposition: only a `keep` row that names a prompt is asked, so an
// advanced, derived or explicit-only row can never be prompted by editing a flag.
func (r Row) Prompted() bool { return r.Disposition == DispositionKeep && r.Prompt != "" }

var defaultTable = buildTable()

func buildTable() []Row {
	const (
		host     = ScopeHost
		repo     = ScopeRepo
		explicit = ScopeExplicit
		keep     = DispositionKeep
		advanced = DispositionAdvanced
		derived  = DispositionDerived
	)
	rows := []Row{
		{Key: "automerge.enabled", Scope: host, Default: "false", Disposition: advanced},
		{Key: "defaultAgent", Scope: host, Default: DefaultAgent, Disposition: advanced},
		{Key: "dispatch.agentBudgetFloors", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.agentLimits", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.concurrencyCap", Scope: host, Default: strconv.Itoa(DefaultHostCapacity), Disposition: advanced},
		{Key: "dispatch.defaultAgent", Scope: host, Default: DefaultAgent, Disposition: advanced},
		{Key: "dispatch.loopEnabled", Scope: host, Default: "false", Disposition: advanced},
		{Key: "dispatch.model", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.planRefined", Scope: host, Default: "false", Disposition: advanced, Grant: GrantUnattendedWrites},
		{Key: "dispatch.repos[].agent", Scope: host, Default: DefaultAgent, Disposition: keep},
		{Key: "dispatch.repos[].concurrencyCap", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.repos[].implementAgent", Scope: host, Default: DefaultStageAgent, Disposition: advanced},
		{Key: "dispatch.repos[].mode", Scope: host, Default: ModePROnly, Disposition: keep, Prompt: PromptDelivery},
		{Key: "dispatch.repos[].planAgent", Scope: host, Default: DefaultStageAgent, Disposition: advanced},
		{Key: "dispatch.repos[].session", Scope: host, Default: DefaultSession, Disposition: keep},
		{Key: "gateCommand", Scope: repo, Default: "", Disposition: derived},
		{Key: "inheritHostPlugins", Scope: explicit, Default: "false", Disposition: advanced, Grant: GrantExternalPlugins},
		{Key: "noSandbox", Scope: explicit, Default: strconv.FormatBool(!DefaultSandboxLaunch), Disposition: advanced},
		{Key: "planning.attended", Scope: host, Default: "false", Disposition: advanced},
		{Key: "refinement.automerge", Scope: repo, Default: RefinementAutomergeOff, Disposition: advanced, Grant: GrantBroaderTrust},
		{Key: "refinement.confirmBeforeApply", Scope: repo, Default: "false", Disposition: advanced},
		{Key: "runtime", Scope: explicit, Default: RuntimeHerdr, Disposition: advanced},
		{Key: "sandbox.azure", Scope: repo, Default: "false", Disposition: advanced, Grant: GrantCloudAccess},
		{Key: "sandbox.dind", Scope: repo, Default: "false", Disposition: derived, Grant: GrantPrivilegedContainers},
		{Key: "sandbox.enabled", Scope: repo, Default: "", Disposition: derived},
		{Key: "sandbox.plugins", Scope: repo, Default: strings.Join(defaultComponents, ","), Disposition: advanced},
		{Key: "sandboxEnv.forward", Scope: host, Default: "", Disposition: advanced, Grant: GrantSharedCredentials},
	}
	slices.SortFunc(rows, func(a, b Row) int { return cmp.Compare(a.Key, b.Key) })
	return rows
}

// Table returns the default table, sorted by key. Each call returns a copy.
func Table() []Row { return slices.Clone(defaultTable) }

// TargetPrompts returns the only prompts the #1750 target flow asks.
func TargetPrompts() []string { return []string{PromptDelivery, PromptAccept} }
