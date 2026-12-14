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

// Delivery modes. Copied from internal/localmode, which #1809 makes consume
// these.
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
		{Key: "defaultAgent", Scope: host, Default: AgentClaude, Disposition: advanced},
		{Key: "dispatch.agentBudgetFloors", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.agentLimits", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.concurrencyCap", Scope: host, Default: "3", Disposition: advanced},
		{Key: "dispatch.defaultAgent", Scope: host, Default: AgentClaude, Disposition: advanced},
		{Key: "dispatch.loopEnabled", Scope: host, Default: "false", Disposition: advanced},
		{Key: "dispatch.model", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.planRefined", Scope: host, Default: "false", Disposition: advanced, Grant: GrantUnattendedWrites},
		{Key: "dispatch.repos[].agent", Scope: host, Default: AgentClaude, Disposition: keep},
		{Key: "dispatch.repos[].concurrencyCap", Scope: host, Default: "", Disposition: advanced},
		{Key: "dispatch.repos[].implementAgent", Scope: host, Default: AgentInherit, Disposition: advanced},
		{Key: "dispatch.repos[].mode", Scope: host, Default: ModePROnly, Disposition: keep, Prompt: PromptDelivery},
		{Key: "dispatch.repos[].planAgent", Scope: host, Default: AgentInherit, Disposition: advanced},
		{Key: "dispatch.repos[].session", Scope: host, Default: DefaultSession, Disposition: keep},
		{Key: "gateCommand", Scope: repo, Default: "", Disposition: derived},
		{Key: "inheritHostPlugins", Scope: explicit, Default: "false", Disposition: advanced, Grant: GrantExternalPlugins},
		{Key: "noSandbox", Scope: explicit, Default: "false", Disposition: advanced},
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
