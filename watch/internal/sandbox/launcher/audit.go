package launcher

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// This file implements `cenci audit`'s posture derivation (ticket #588): a
// read-only report of the effective sandbox security posture the launcher
// WOULD apply for a given Options — mounts (ro/rw), env var NAMES, network
// mode, nested-Docker (dind) mode, credential sources, named volumes, image
// type, and opt-in boundary weakenings. Posture is derived by reusing the
// same assemble* construction methods Launch (launch.go) already calls
// (assembleVolumeMounts, assembleEnv, validateCredentials,
// assembleOptionalFeatures) — Audit must never re-derive that construction
// independently, or the report and the real launch argv could silently
// drift apart. Audit never launches, attaches, or starts the daemon.
//
// Ticket #627 additive schema migration: when a runtime is resolved
// (e.Runtime != "", see NewForAuditWithRuntime in engine.go) and the scoped
// container is actually running, Audit derives Posture from the container's
// real inspected state (basis:"running", audit_observed.go) instead of the
// hypothetical construction above (basis:"planned", buildPlannedPosture).
// Both bases share the exact same Posture shape; existing JSON consumers
// that don't check the new top-level `basis`/`inspectWarning` fields keep
// working unchanged. A runtime-less Engine (NewForAudit) always stays
// basis:"planned", identical to Audit's pre-#627 behavior.

// -- Posture and its nested types ---------------------------------------
//
// Field names and JSON tags below are the STABLE, scriptable JSON schema
// (`cenci audit --json`) confirmed during planning; do not rename a field
// without updating both the JSON consumers and docs/cli-conventions.md.

// ImageType enumerates Posture.Image.Type.
const (
	ImageTypeMonolith = "monolith"
	ImageTypeRepo     = "repo"
)

// NetworkMode enumerates Posture.Network.Mode.
const (
	NetworkModeBridge = "bridge"
	NetworkModeHost   = "host"
)

// DindSource enumerates Posture.Dind.Source: which input decided whether
// dind is on, mirroring ResolveDind's own precedence (flag > repo config,
// with --no-dind always winning as "off"). DindSourceObserved/
// DindSourceUnknown are ticket #627's observed-mode additions:
// DindSourceObserved attributes an observed on/off state to the running
// container's own inspect data (label or legacy signals) rather than a
// planned flag/config input; DindSourceUnknown is the explicit,
// non-reassuring attribution for an unrecognized cenci-sand.dind label
// value — it must never collapse into a confident "disabled" (#598).
// DindSourcePlatformUnsupported is #962's addition: dind WAS requested (by
// flag or repo config) but the host can never register sysbox-runc, so the
// launch degraded to dind-off — an off state that must stay distinguishable
// from DindSourceOff's "nobody asked for it".
const (
	DindSourceFlag                = "flag"
	DindSourceConfig              = "config"
	DindSourceOff                 = "off"
	DindSourceObserved            = "observed"
	DindSourceUnknown             = "unknown"
	DindSourcePlatformUnsupported = "platform-unsupported"
)

// Basis enumerates Posture.Basis (ticket #627): whether the report reflects
// a scoped container's actual, inspected running state (PostureBasisRunning)
// or a hypothetical next-launch derivation (PostureBasisPlanned) — the only
// two values; an inspect/read/ps failure on a running container still
// reports PostureBasisPlanned, paired with a non-empty InspectWarning, never
// a third value.
const (
	PostureBasisRunning = "running"
	PostureBasisPlanned = "planned"
)

// Mount kind classifications for Posture.Mounts[].Kind. Every mount Audit
// reports must classify into exactly one of these — never a bare/unlabeled
// mount — so a reader can tell at a glance what each host path is for.
const (
	MountKindWorkspace      = "workspace"
	MountKindHomeVolume     = "home-volume"
	MountKindAgentCLIVolume = "agent-cli-volume"
	MountKindDindVolume     = "dind-volume"
	MountKindGitconfig      = "gitconfig"
	MountKindCenciBin       = "cenci-bin"
	MountKindCenciSocket    = "cenci-socket"
	MountKindClaudeCreds    = "claude-creds"
	MountKindCodexCreds     = "codex-creds"
	MountKindOpencodeCreds  = "opencode-creds"
	MountKindGhCreds        = "gh-creds"
	MountKindAzureCreds     = "azure-creds"
	MountKindAddedDir       = "added-dir"
	MountKindHostContent    = "host-content"

	// MountKindUnknown is an explicit sentinel for a mount destination that
	// doesn't match any case in mountKindForDestination's switch — a visible
	// drift signal (rather than a silent, unlabeled "") if a future change to
	// assembleVolumeMounts/validateCredentials adds a new mount destination
	// without updating this switch.
	MountKindUnknown = "unknown"
)

// Credential source type identifiers for Posture.CredentialSources[].Type.
const (
	CredentialTypeClaude   = "claude"
	CredentialTypeCodex    = "codex"
	CredentialTypeOpencode = "opencode"
	CredentialTypeGh       = "gh"
	CredentialTypeAzure    = "azure"
)

// Credential probe states for Posture.CredentialSources[].Probe (ticket
// #598): distinguishes a plain-absent host credential file
// (CredentialProbeMissing) from a stat/read failure that is NOT a simple
// absence — a directory sitting at the expected path, a permission-denied
// stat, or any other unreadable state (CredentialProbeError) — so a probe
// failure is never silently collapsed into a reassuring "absent" result.
// CredentialProbePresent means the path is a readable regular file (the
// same condition isRegularFile in launch.go checks for the real mount
// plan).
const (
	CredentialProbePresent = "present"
	CredentialProbeMissing = "missing"
	CredentialProbeError   = "error"
)

// ImagePosture is Posture.Image: the resolved image reference and whether it
// is the shared monolith or a repo-opted-in image (scope.UsingRepoImage).
type ImagePosture struct {
	Reference string `json:"reference"`
	Type      string `json:"type"`
}

// WorkspacePosture is Posture.Workspace: the host directory bind-mounted
// into the container and its container-side mount point. The workspace bind
// is always read-write (the agent edits the checkout in place); ReadOnly is
// carried explicitly rather than assumed so a future read-only workspace
// mode doesn't silently go unreported.
type WorkspacePosture struct {
	HostPath      string `json:"hostPath"`
	ContainerPath string `json:"containerPath"`
	ReadOnly      bool   `json:"readOnly"`
}

// NetworkPosture is Posture.Network: the container network mode and whether
// it is weakened from the default-safe bridge mode (only --host-network
// weakens it; see BoundaryWeakening's doc comment for why dind is never
// counted here).
type NetworkPosture struct {
	Mode     string `json:"mode"`
	Weakened bool   `json:"weakened"`
}

// DindPosture is Posture.Dind: nested-Docker (sysbox-isolated) mode.
// Runtime/StorageVolume/Note are only meaningful when Enabled is true.
//
// dind is deliberately reported in its OWN object here, outside
// BoundaryWeakenings — a confirmed Q&A decision from planning: dind gets its
// own "Nested Docker (sysbox-isolated)" section (WriteText) / top-level JSON
// object, not a boundary-weakening entry, because it is a sysbox-isolated
// opt-in feature with its own dedicated OCI runtime boundary, not a
// weakening of the container's own isolation the way --host-network is.
type DindPosture struct {
	Enabled       bool   `json:"enabled"`
	Source        string `json:"source"`
	Runtime       string `json:"runtime,omitempty"`
	StorageVolume string `json:"storageVolume,omitempty"`
	Note          string `json:"note,omitempty"`
}

// MountPosture is one entry of Posture.Mounts: a single bind or named-volume
// mount the launcher would create, classified by Kind (see the MountKind*
// consts). ReadOnly is derived from the trailing ":ro" suffix on the
// assemble* methods' "-v" argument value, never assumed from the mount's
// purpose.
type MountPosture struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	ReadOnly    bool   `json:"readOnly"`
	Kind        string `json:"kind"`
}

// VolumePosture is one entry of Posture.Volumes: a named container-runtime
// volume (as opposed to a host bind mount) the launch would reference.
type VolumePosture struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// EnvVarName is one entry of Posture.Env: a create-time environment variable
// NAME the container would receive. It deliberately carries no Value field —
// not "a Value field that happens to stay empty," an actual absence at the
// type level, so a future accidental assignment can't silently reintroduce a
// secret-leak regression through this type. Secret is a classification FLAG
// only — never a value — classified against the same resolved secret-name set
// ForwardedEnv's Secret uses (isSecretEnvName). Since #1201 no built-in secret
// is a create-time name (CONTEXT7_API_KEY is reported under ForwardedEnv, not
// here), so for Env the classification is a guard: a secret name that ever
// reappears in a create-time env arg is still marked secret.
type EnvVarName struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
}

// ForwardedEnvVar is one entry of Posture.ForwardedEnv: a per-exec
// (not create-time) environment variable NAME actually forwarded for this
// agent/opts combination (mirrors Launch's execEnvArgs construction —
// provider API keys are scoped per agent and only listed here when they
// would actually be forwarded, and so are the names the user lists in
// sandboxEnv.forward, #1016). Secret marks whether the variable's value is
// sensitive (true for provider API keys and for every configured
// sandboxEnv.forward name); like EnvVarName, this type never
// carries the value itself.
type ForwardedEnvVar struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
}

// CredentialSource is one entry of Posture.CredentialSources: a host
// credential file (or absence of one) for Type. HostPath is always the
// resolved host-side path regardless of Present, so an operator can see
// exactly where cenci expects to find it even when it's missing. Present is
// true only when Probe is CredentialProbePresent (a readable regular file);
// it is false, never an error, for both a missing file and a probe failure
// — Audit's non-fatal credential handling. Probe additionally distinguishes
// those two false-Present cases (CredentialProbeMissing vs
// CredentialProbeError), so an unreadable/non-regular-file state is never
// silently collapsed into a reassuring "absent". Applicable reports whether
// Type's credential ever applies to the audited agent at all (mirroring the
// per-agent mount-plan rules in launch.go: claude/gh apply to every
// agent, codex only to "codex", opencode only to "opencode"). Staged
// reports whether the credential is ACTUALLY staged for this specific
// launch — read directly from the already-computed mount set Audit builds
// (assembleVolumeMounts/validateCredentials), never independently
// re-derived, so audit and the real launch argv cannot silently drift
// apart. The invariant `Staged implies Applicable && Present` always holds.
type CredentialSource struct {
	Type       string `json:"type"`
	HostPath   string `json:"hostPath"`
	Present    bool   `json:"present"`
	Probe      string `json:"probe"`
	Applicable bool   `json:"applicable"`
	Staged     bool   `json:"staged"`
}

// BoundaryWeakening is one entry of Posture.BoundaryWeakenings: an opt-in
// setting that weakens what crosses the container's boundary from its
// default-safe configuration. Four kinds exist: the --host-network flag (see
// assembleOptionalFeatures's own warning), the --add-dir flag (#737, one entry
// per added directory), a host Docker/Podman socket mount (observed mode
// only), and each name in the user's sandboxEnv.forward config that widens the
// forward set for the audited agent (#1016; Option is "sandboxEnv.forward",
// one entry per name). dind is NEVER listed here — see DindPosture's doc
// comment.
//
// HostPath and ContainerPath are only set by --add-dir entries, which carry
// the mount they describe as structured fields so --json consumers need not
// parse the Effect prose; omitempty keeps every other entry's JSON
// byte-identical to what it was before they existed.
type BoundaryWeakening struct {
	Option        string `json:"option"`
	Active        bool   `json:"active"`
	Effect        string `json:"effect"`
	HostPath      string `json:"hostPath,omitempty"`
	ContainerPath string `json:"containerPath,omitempty"`
}

// Posture is the full effective sandbox security posture `cenci audit`
// reports for a given Options: everything the launcher would apply for the
// current repo/agent/flags, human-readable via WriteText or as stable JSON.
// It never carries a secret/credential VALUE anywhere in its field set —
// only names, sources, and mount/staging status (see EnvVarName/
// ForwardedEnvVar/CredentialSource's doc comments).
type Posture struct {
	AgentVersion *AgentVersionPosture `json:"agentVersion,omitempty"`
	// Basis is the running/planned discriminator (ticket #627): see the
	// PostureBasis* consts. Always exactly "running" or "planned" — never
	// omitted, never a third value.
	Basis    string `json:"basis"`
	Agent    string `json:"agent"`
	Scope    string `json:"scope"`
	RepoRoot string `json:"repoRoot,omitempty"`

	Image     ImagePosture     `json:"image"`
	Workspace WorkspacePosture `json:"workspace"`
	Network   NetworkPosture   `json:"network"`
	Dind      DindPosture      `json:"dind"`

	Mounts             []MountPosture      `json:"mounts"`
	HostContent        *HostContentPosture `json:"hostContent,omitempty"`
	Preferences        *PreferencePosture  `json:"preferences,omitempty"`
	Volumes            []VolumePosture     `json:"volumes"`
	Env                []EnvVarName        `json:"env"`
	ForwardedEnv       []ForwardedEnvVar   `json:"forwardedEnv"`
	CredentialSources  []CredentialSource  `json:"credentialSources"`
	BoundaryWeakenings []BoundaryWeakening `json:"boundaryWeakenings"`

	// AzureCredentials is the launcher's Azure staging decision (#1803): the one
	// decision the audit's Azure mounts, the create argv and a reuse check are all
	// gated on. Always present, on both bases; the running basis copies it from
	// the planned posture, because it reports what the next launch decides, not
	// what the running container has (that is AzureContainerStaging).
	AzureCredentials AzureCredentialsPosture `json:"azureCredentials"`

	// AzureContainerStaging is what the running container was created with,
	// "staged" or "none", taken from its inspected mounts (#1894). Set only on a
	// running basis, so it is omitted from JSON on a planned one. "none" does not
	// mean the home volume holds no Azure copies.
	AzureContainerStaging string `json:"azureContainerStaging,omitempty"`

	ReseedCreds bool `json:"reseedCreds"`

	// InspectWarning is non-empty exactly when a running scoped container's
	// actual posture could NOT be verified (a ps/daemon failure or a
	// malformed/unreadable inspect response) — Basis is still "planned" in
	// that case (never "running"), and this warning is the signal that
	// suppresses WriteText/WriteExplanation's reassuring "default-safe
	// baseline" line (Q2, ticket #627). Empty (and omitted from JSON) for
	// both a genuinely absent/stopped container and a successful observed
	// inspect — neither is an inspect failure.
	InspectWarning string `json:"inspectWarning,omitempty"`
}

// AzureCredentialsPosture is Posture.AzureCredentials: whether the launcher
// stages the host's Azure credentials, the closed-set reason and a one-line
// remedy (#1803). Remedy is always present and empty when staged. It never
// carries credential contents.
type AzureCredentialsPosture struct {
	Staged bool   `json:"staged"`
	Reason string `json:"reason"`
	Remedy string `json:"remedy"`
}

// writeText renders the decision as one line of the human report, under the
// credential sources and after label: "staged", or the closed-set reason with
// its remedy. A posture with no recorded decision (an empty Reason, never one
// Audit builds) prints nothing rather than a line that claims either outcome.
func (a AzureCredentialsPosture) writeText(w io.Writer, label string) {
	switch {
	case a.Reason == "":
		return
	case a.Staged:
		_, _ = fmt.Fprintf(w, "  %s: %s\n", label, a.Reason)
	default:
		_, _ = fmt.Fprintf(w, "  %s: not staged (%s): %s\n", label, a.Reason, a.Remedy)
	}
}

// -- Audit -----------------------------------------------------------------

// Audit derives the effective sandbox security posture the launcher WOULD
// apply for opts — reusing the same assemble* construction methods Launch
// already calls (assembleVolumeMounts, assembleEnv, validateCredentials,
// assembleOptionalFeatures) rather than re-deriving them, plus ResolveDind
// for dind attribution and a read-only wiring probe (cenciWiringReadOnly)
// in place of Launch's resolveCenciWiring (which starts the daemon as a
// side effect — Audit never does). Audit never launches, attaches, or
// starts the daemon.
//
// Unlike validateCredentials' use inside Launch (a hard launch-blocking
// error when required auth is absent), Audit treats a missing credential as
// non-fatal: it is recorded in the returned Posture's CredentialSources as
// present:false, never surfaced as a returned error.
//
// A UsageError (see launch.go's UsageError/IsUsage) from ResolveDind (e.g.
// --dind combined with --no-dind, or --dind requested outside repo scope)
// is still returned as an error — that is a caller input-validation
// failure, not a credential/environment condition Audit degrades through.
// A plain (non-usage) error from ResolveDind — an unreadable, malformed, or
// wrong-typed .cenci/config.json surfaced by RepoDindConfig — is likewise
// returned unmodified as a hard error (exit 1), not degraded to a warning
// finding: corrupt stored config must never silently render an audit report
// under an assumed dind-off posture (#632). The same applies to
// ResolveSandboxPlugins' resolution of "sandbox.plugins" (#1002), resolved
// right after dind and passed into assembleEnv alongside dindOn: a
// malformed or unrecognized plugins value hard-fails Audit exactly like
// Launch, never silently falling back to the default plugin pair.
//
// Audit loads the secret-name set once (loadSecretEnvSet: the built-in names
// merged with the user fleet config's sandboxEnv.forward, #1016) and delegates
// to auditWithSecrets; DryRun calls auditWithSecrets directly with the set its
// own launch context already resolved, so argv redaction and the Posture share
// one set. A malformed sandboxEnv.forward is returned unmodified as a hard
// error (a plain, path-bearing, non-usage error, exit 1) before any runtime
// call, exactly like the repo config failures above: an audit must never render
// a report under an assumed built-in-only forward set.
func (e *Engine) Audit(opts Options) (Posture, error) {
	secrets, err := loadSecretEnvSet()
	if err != nil {
		return Posture{}, err
	}
	return e.auditWithSecrets(opts, secrets, nil)
}

// auditWithSecrets is Audit's body, classifying and reporting secrets against
// the caller-supplied resolved set. azure is the Azure staging decision the
// caller already took (DryRun, whose clone has no runtime to classify the image
// with); nil makes it decide here, the way Audit does.
func (e *Engine) auditWithSecrets(opts Options, secrets secretEnvSet, azure *AzureDecision) (result Posture, auditErr error) {
	agent := opts.Agent
	if agent == "" {
		agent = "claude"
	}
	if err := ValidateAgent(agent); err != nil {
		return Posture{}, err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return Posture{}, fmt.Errorf("cannot determine working directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Posture{}, fmt.Errorf("cannot determine home directory: %w", err)
	}
	scope := ComputeScope(agent, opts.Name, cwd, home)

	dindOn, dindDegraded, err := resolveDindForHost(opts, scope)
	if err != nil {
		return Posture{}, err
	}

	plugins, err := ResolveSandboxPlugins(scope)
	if err != nil {
		return Posture{}, err
	}

	// Same fail-closed treatment as dind and plugins above: a malformed
	// "sandbox.azure", or a malformed host grant or denial for a repository that
	// requests it, is a hard error, never an audit report rendered under an
	// assumed "no Azure credentials staged" posture. Only the config is read here;
	// the decision (which also classifies the image) is taken below, after every
	// other config read.
	azureConfig, err := readAzurePolicy(scope, home)
	if err != nil {
		return Posture{}, err
	}

	// The same resolver Launch uses (#737): a path a launch would refuse is a
	// usage error here too, never an audit report for a mount that could not
	// exist.
	addDirs, err := resolveAddDirs(opts.AddDirs, scope, home)
	if err != nil {
		return Posture{}, err
	}
	profile, err := resolveHostProfile(agent, scope, home)
	if err != nil {
		return Posture{}, err
	}
	version, err := profile.versionPolicy()
	if err != nil {
		return Posture{}, err
	}
	// Report the effective version only after we know whether this is a
	// running workload or a planned launch. Failed audits have no posture.
	if version.Mode != "" {
		defer func() {
			if auditErr == nil {
				name := ""
				if result.Basis == PostureBasisRunning {
					name = scope.ContainerName
				}
				result.AgentVersion = e.describeHostVersion(agent, name, version, false)
			}
		}()
	}
	if err := profile.rejectWritableOverlaps(addDirs); err != nil {
		return Posture{}, err
	}

	cenciBin, socketDir, cenciAvailable := cenciWiringReadOnly()

	// The one decision launch creates under: the mounts below are gated on it, so
	// the report and the create argv cannot disagree about what is staged.
	var decision AzureDecision
	if azure != nil {
		decision = *azure
	} else {
		decision = e.decideAzure(azureConfig, scope)
	}

	mountArgs := e.assembleVolumeMounts(agent, cenciBin, socketDir, cenciAvailable, scope, home, dindOn, decision.Staged, addDirs)
	envArgs := e.assembleEnv(agent, scope, opts, dindOn, plugins)
	featureArgs := e.assembleOptionalFeatures(opts)

	// Non-fatal per Audit's contract: a missing codex/opencode credential
	// would hard-fail Launch (validateCredentials' returned error), but
	// Audit only records absence in CredentialSources below — the emitted
	// mount args (nil on failure) are still reused for mount classification.
	credArgs, _ := e.validateCredentials(agent, home)

	allMountArgs := make([]string, 0, len(mountArgs)+len(credArgs))
	allMountArgs = append(allMountArgs, mountArgs...)
	allMountArgs = append(allMountArgs, credArgs...)
	mounts := classifyMounts(allMountArgs)
	mounts = append(mounts, profile.Mounts...)

	// stagedKinds is the authoritative "is it actually staged" signal for
	// credentialSources below: every credential MountKind that made it into
	// the already-computed mounts slice above (derived from
	// assembleVolumeMounts + validateCredentials) is staged for this launch.
	// Reading from this computed set — rather than independently
	// re-evaluating the mount plan's staging rules — keeps Audit from
	// drifting away from what Launch would actually do (audit.go:14-23).
	stagedKinds := make(map[string]bool, len(mounts))
	for _, m := range mounts {
		stagedKinds[m.Kind] = true
	}

	allEnvArgs := make([]string, 0, len(mountArgs)+len(envArgs))
	allEnvArgs = append(allEnvArgs, mountArgs...)
	allEnvArgs = append(allEnvArgs, envArgs...)

	planned := buildPlannedPosture(agent, scope, home, opts, dindOn, dindDegraded, mounts, allEnvArgs, featureArgs, stagedKinds, secrets)
	planned.AzureCredentials = decision.posture()
	if profile.preferences.Source != "" {
		planned.Preferences = &profile.preferences.PreferencePosture
	}
	if len(profile.Mounts) > 0 {
		planned.HostContent = &HostContentPosture{Configured: profile.Mounts, Status: "planned"}
	}

	// Observed-mode dispatch (ticket #627): only attempted when a runtime is
	// resolved (e.Runtime != "") — a runtime-less Engine (NewForAudit) always
	// stays planned, keeping every pre-existing pure-planned unit test
	// hermetic (Architectural Context: "NewForAudit stays runtime-less").
	if e.Runtime == "" {
		return planned, nil
	}

	running, err := e.containerRunning(scope.ContainerName)
	if err != nil {
		// A ps/daemon failure is inconclusive for container disposition — not
		// evidence the container is absent — so it must never collapse to the
		// clean planned baseline (mirrors diagnose.go's
		// containerExistenceFinding classification, #572). Still returned as
		// a report (nil error, exit 0), never a hard failure.
		planned.InspectWarning = fmt.Sprintf("container disposition could not be determined (%s ps failed: %v); showing the planned posture only, not the running container's actual state", e.Runtime, err)
		return planned, nil
	}
	if !running {
		// A never-launched and a stopped/stale container are indistinguishable
		// at this probe (`ps` only lists running containers) and both
		// legitimately report the unweakened planned posture with no warning
		// — this is not an inspect failure (AC #3).
		return planned, nil
	}

	observed, err := e.deriveObservedPosture(scope, agent, home, opts, planned, profile)
	if err != nil {
		// A malformed/unreadable inspect response on a genuinely running
		// container must never be silently read as the permissive planned
		// baseline (Q2, AC #9/#11) — degrade to a warning, never a hard
		// failure or basis:"running".
		planned.InspectWarning = fmt.Sprintf("the running container's actual posture could not be verified (%v); showing the planned posture only, not the running container's actual state", err)
		return planned, nil
	}
	if planned.Preferences != nil {
		observed.Preferences = planned.Preferences
		if observed.HostContent != nil && observed.HostContent.Status == "recreate" {
			observed.Preferences.Status = "container requires recreation"
		} else {
			e.readPreferenceReport(scope.ContainerName, agent, observed.Preferences)
		}
	}
	return observed, nil
}

// buildPlannedPosture builds the hypothetical next-launch Posture
// (basis:"planned") from the already-computed mount/env/feature/dind inputs
// — the single construction site both Audit's runtime-less path and its
// observed-mode fallback (ps/inspect failure) share, so neither can silently
// re-derive a different planned posture (audit.go:14-23).
func buildPlannedPosture(agent string, scope Scope, home string, opts Options, dindOn, dindDegraded bool, mounts []MountPosture, allEnvArgs []string, featureArgs []string, stagedKinds map[string]bool, secrets secretEnvSet) Posture {
	imageType := ImageTypeMonolith
	if scope.UsingRepoImage {
		imageType = ImageTypeRepo
	}

	// boundaryWeakenings is non-nil, so appending the configured forwards keeps
	// an empty result a JSON [] and never null.
	weakenings := append(boundaryWeakenings(featureArgs, mounts), configuredForwardWeakenings(agent, secrets)...)

	return Posture{
		Basis:    PostureBasisPlanned,
		Agent:    agent,
		Scope:    scope.WorkspaceScope,
		RepoRoot: scope.RepoRoot,

		Image: ImagePosture{Reference: scope.Image, Type: imageType},
		Workspace: WorkspacePosture{
			HostPath:      scope.WorkspaceBindHost,
			ContainerPath: workspaceContainer,
			ReadOnly:      false,
		},
		Network: networkPosture(featureArgs),
		Dind:    dindPosture(dindOn, dindDegraded, opts, scope),

		Mounts:             mounts,
		Volumes:            namedVolumes(mounts),
		Env:                classifyEnvNames(allEnvArgs, secrets),
		ForwardedEnv:       forwardedEnvVars(agent, secrets),
		CredentialSources:  credentialSources(home, agent, stagedKinds),
		BoundaryWeakenings: weakenings,

		ReseedCreds: opts.ReseedCreds,
	}
}

// classifyMounts parses every "-v <source>:<destination>[:ro]" pair out of
// args (as emitted by assembleVolumeMounts/validateCredentials) into a
// MountPosture, classified by destination via mountKindForDestination.
func classifyMounts(args []string) []MountPosture {
	mounts := make([]MountPosture, 0, len(args)/2)
	for i := 0; i < len(args); i++ {
		if args[i] != "-v" || i+1 >= len(args) {
			continue
		}
		parts := strings.SplitN(args[i+1], ":", 3)
		if len(parts) < 2 {
			continue
		}
		source, destination := parts[0], parts[1]
		mounts = append(mounts, MountPosture{
			Source:      source,
			Destination: destination,
			ReadOnly:    len(parts) == 3 && parts[2] == "ro",
			Kind:        mountKindForDestination(destination),
		})
	}
	return mounts
}

// mountKindForDestination classifies a mount's container-side destination
// path into exactly one MountKind* constant, mirroring every destination
// assembleVolumeMounts/validateCredentials ever emit — so classifyMounts
// never has to guess.
func mountKindForDestination(destination string) string {
	if destination == hostContentRoot || strings.HasPrefix(destination, hostContentRoot+"/") {
		return MountKindHostContent
	}
	// Azure is the one credential staged as a SET of files under a shared
	// directory (assembleVolumeMounts loops over azureCredFiles), so it is
	// matched by that directory prefix rather than by one exact destination
	// per file — adding a file to azureCredFiles then classifies correctly
	// without a second edit here.
	if strings.HasPrefix(destination, azureCredsStageDir+"/") {
		return MountKindAzureCreds
	}

	// --add-dir mounts (#737) sit one level under /repos, matched as a path
	// prefix with its trailing separator so /repos-evil/x is not an added dir.
	if strings.HasPrefix(destination, addDirContainerRoot+"/") {
		return MountKindAddedDir
	}

	switch destination {
	case workspaceContainer:
		return MountKindWorkspace
	case "/home/dev":
		return MountKindHomeVolume
	case "/opt/cenci-agent":
		return MountKindAgentCLIVolume
	case "/var/lib/docker":
		return MountKindDindVolume
	case "/home/dev/.gitconfig":
		return MountKindGitconfig
	case "/usr/local/bin/cenci":
		return MountKindCenciBin
	case cenciSocketMountDest:
		return MountKindCenciSocket
	case "/tmp/host-claude-creds/.credentials.json":
		return MountKindClaudeCreds
	case "/tmp/host-codex-creds/auth.json":
		return MountKindCodexCreds
	case "/tmp/host-opencode-creds/auth.json":
		return MountKindOpencodeCreds
	case "/tmp/host-gh-config/hosts.yml":
		return MountKindGhCreds
	default:
		return MountKindUnknown
	}
}

// namedVolumes filters mounts down to the ones backed by a named
// container-runtime volume rather than a host bind mount — every host bind
// mount's Source is an absolute host path, while every named volume's
// Source (scope.VolumeName, AgentCLIVolumeName, scope.DindVolumeName) never
// starts with "/".
func namedVolumes(mounts []MountPosture) []VolumePosture {
	volumes := make([]VolumePosture, 0, len(mounts))
	for _, m := range mounts {
		if strings.HasPrefix(m.Source, "/") {
			continue
		}
		volumes = append(volumes, VolumePosture{Name: m.Source, Kind: m.Kind})
	}
	return volumes
}

// classifyEnvNames parses every "-e" flag's following token out of args (as
// emitted by assembleVolumeMounts/assembleEnv, or by assembleExecEnv for the
// forwarded-env report) into an EnvVarName carrying only the NAME — never the
// value — with Secret set via isSecretEnvName against the resolved set
// (ticket #598). Create-time args carry no built-in secret since #1201, so
// for them the classification is a guard: a secret name that ever reappears
// in a create-time "-e" is still marked secret rather than slipping through
// unflagged. Classification does not depend on the agent. Handles both the
// "-e NAME=value" form (non-secret env, e.g. TERM) and the bare "-e NAME"
// form (provider secret passthroughs, since ticket #759) — the split on "="
// is a no-op when the token has none.
func classifyEnvNames(args []string, secrets secretEnvSet) []EnvVarName {
	envs := make([]EnvVarName, 0, len(args)/2)
	for i := 0; i < len(args); i++ {
		if args[i] != "-e" || i+1 >= len(args) {
			continue
		}
		name := args[i+1]
		if idx := strings.IndexByte(name, '='); idx >= 0 {
			name = name[:idx]
		}
		envs = append(envs, EnvVarName{Name: name, Secret: isSecretEnvName(secrets, name)})
	}
	return envs
}

// postureEnvVarNames are the non-secret per-exec forwards whose VALUE changes
// how the session behaves rather than merely identifying it, so `cenci audit`
// must report them alongside the secret-classified provider keys (#1087).
// CENCI_ATTENDED decides whether a lean-planning session asks its clarifying
// question in chat or posts it to the ticket and stops — an operator auditing
// a sandbox has to be able to see which of those a launch would do. The pure
// identity/plumbing forwards (TMUX_PANE, CENCI_TMUX_SOCKET, CENCI_SANDBOX,
// CENCI_SANDBOX_AGENT) stay out: they say who the session is, not what it is
// permitted to do, and ForwardedEnv is a posture report. CENCI_LAUNCH_ID
// (#1252), CENCI_SANDBOX_CONTAINER and CENCI_SANDBOX_RUNTIME (#1292) are the
// same kind of identity forward: Launch adds them outside assembleExecEnv (only
// after the pane tag succeeds), so audit never sees them, and the only place
// they surface is the dry-run attach argv. CENCI_SANDBOX_HERDR_SCOPE (#1884) is
// one more: added only on a Herdr launch whose terminal label was written, and
// never in a dry run.
//
// CENCI_ATTENDED_ORIGIN (#1464) belongs here too: it records whether that
// attended value was pinned by the dispatcher or read from the host config,
// which decides whether the pipeline's unattended gate treats a "0" session as
// dispatched.
//
// CENCI_STOP_QUESTIONS (#1630) belongs here too: forwarded only as "pane"
// beside an attended value of "0", it decides whether a dispatched Claude
// session asks its stop question in its own pane or on the ticket, so `cenci
// audit` lists it exactly when this launch would forward it.
var postureEnvVarNames = map[string]bool{
	attendedEnvName:       true,
	attendedOriginEnvName: true,
	run.StopQuestionsEnv:  true,
}

// isSecretEnvName reports whether name is a registered secret env var name
// whose value must never be shown — a thin wrapper over the resolved set's
// Has, so create-time env (classifyEnvNames), forwarded exec env
// (forwardedEnvVars) and dry-run redaction all classify from the same set.
func isSecretEnvName(secrets secretEnvSet, name string) bool {
	return secrets.Has(name)
}

// forwardedEnvVars reports the per-exec forwards assembleExecEnv would
// actually make for agent that belong in a security/behavior posture — names
// only, never values: the provider API keys and the user's configured
// sandboxEnv.forward names (Secret:true, and only when the corresponding host
// env var is actually set, matching assembleExecEnv's own "only listed when
// they would actually be forwarded" behavior), plus the non-secret posture
// forwards registered in postureEnvVarNames (Secret:false, #1087).
func forwardedEnvVars(agent string, secrets secretEnvSet) []ForwardedEnvVar {
	envNames := classifyEnvNames(assembleExecEnv(agent, secrets), secrets)
	forwarded := make([]ForwardedEnvVar, 0, len(envNames))
	for _, name := range envNames {
		switch {
		case isSecretEnvName(secrets, name.Name):
			forwarded = append(forwarded, ForwardedEnvVar{Name: name.Name, Secret: true})
		case postureEnvVarNames[name.Name]:
			forwarded = append(forwarded, ForwardedEnvVar{Name: name.Name, Secret: false})
		}
	}
	return forwarded
}

// credentialSourceSpecs are the fixed host credential paths Audit always
// probes, regardless of which agent is being audited — an operator can see
// exactly where cenci expects each credential type even when it's missing
// or belongs to a different agent than the one currently selected. kind is
// the MountKind* this credential type stages as (mountKindForDestination's
// classification of its container-side destination), used to look up
// whether it made it into the already-computed mounts set (Staged).
var credentialSourceSpecs = []struct {
	typ      string
	kind     string
	pathFrom func(home string) string
}{
	{CredentialTypeClaude, MountKindClaudeCreds, func(home string) string {
		return filepath.Join(home, ".claude", ".credentials.json")
	}},
	{CredentialTypeCodex, MountKindCodexCreds, func(home string) string {
		return filepath.Join(home, ".codex", "auth.json")
	}},
	{CredentialTypeOpencode, MountKindOpencodeCreds, func(home string) string {
		return filepath.Join(home, ".local", "share", "opencode", "auth.json")
	}},
	{CredentialTypeGh, MountKindGhCreds, func(home string) string {
		return filepath.Join(home, ".config", "gh", "hosts.yml")
	}},
	// Azure stages a set of files (azureCredFiles), but azureProfile.json is
	// the one that decides whether there is a login at all — the other two are
	// the token cache and service-principal secrets belonging to the identity
	// it names. So it is the probe path; Staged still reflects the whole set,
	// since every file in it classifies as MountKindAzureCreds.
	{CredentialTypeAzure, MountKindAzureCreds, func(home string) string {
		return filepath.Join(home, ".azure", "azureProfile.json")
	}},
}

// credentialAppliesToAgent reports whether typ's credential is ever staged
// for agent at all, mirroring the mount plan's per-agent rules: claude/gh
// creds are staged for every agent by assembleVolumeMounts; codex
// creds only for agent=="codex" and opencode creds only for
// agent=="opencode" (both gated in validateCredentials).
func credentialAppliesToAgent(typ, agent string) bool {
	switch typ {
	case CredentialTypeCodex:
		return agent == "codex"
	case CredentialTypeOpencode:
		return agent == "opencode"
	default:
		return true
	}
}

// credentialSources reports every credential type's resolved host path,
// three-state probe result, selected-agent applicability, and actual
// staging status for this launch — never a secret value. stagedKinds is the
// set of credential MountKinds Audit already found in its computed mounts
// slice (see Audit's stagedKinds comment); Staged is read from it directly,
// never independently re-derived, so it can never drift from what Launch
// would actually stage.
func credentialSources(home, agent string, stagedKinds map[string]bool) []CredentialSource {
	sources := make([]CredentialSource, 0, len(credentialSourceSpecs))
	for _, spec := range credentialSourceSpecs {
		path := spec.pathFrom(home)
		probe := probeCredentialFile(path)
		sources = append(sources, CredentialSource{
			Type:       spec.typ,
			HostPath:   path,
			Present:    probe == CredentialProbePresent,
			Probe:      probe,
			Applicable: credentialAppliesToAgent(spec.typ, agent),
			Staged:     stagedKinds[spec.kind],
		})
	}
	return sources
}

// probeCredentialFile classifies path's filesystem state into one of the
// three CredentialProbe* states: CredentialProbeMissing when the path does
// not exist (errors.Is(err, fs.ErrNotExist) — the
// watch/docs/go-gotchas.md-documented way to classify a filesystem-call
// error), CredentialProbeError for any other
// stat failure or a path that exists but is not a regular file (e.g. a
// directory sitting where a credential file is expected), and
// CredentialProbePresent for a readable regular file — the same condition
// isRegularFile (launch.go) checks for the real mount plan. This is an
// audit-local helper: launch.go's isRegularFile stays unchanged, since the
// mount plan itself must keep collapsing "not a regular file" into a single
// false rather than distinguishing why.
func probeCredentialFile(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return CredentialProbeMissing
		}
		return CredentialProbeError
	}
	if !info.Mode().IsRegular() {
		return CredentialProbeError
	}
	return CredentialProbePresent
}

// networkPosture classifies assembleOptionalFeatures' emitted args: a
// "--network host" pair means --host-network was requested, weakening the
// default-safe bridge network.
func networkPosture(featureArgs []string) NetworkPosture {
	for i := 0; i < len(featureArgs); i++ {
		if featureArgs[i] == "--network" && i+1 < len(featureArgs) && featureArgs[i+1] == "host" {
			return NetworkPosture{Mode: NetworkModeHost, Weakened: true}
		}
	}
	return NetworkPosture{Mode: NetworkModeBridge, Weakened: false}
}

// boundaryWeakenings reports every active opt-in isolation-weakening FLAG:
// --host-network (from featureArgs) and one --add-dir entry per added-dir
// mount (from the already-computed mounts, #737 — read from the classified
// mounts, like staging, so it cannot drift from what Launch would mount).
// See BoundaryWeakening's doc comment — dind is deliberately never included
// here (see DindPosture's doc comment), and the config-driven
// sandboxEnv.forward entries are added by configuredForwardWeakenings.
// Returns a non-nil, zero-length slice (never a slice of inactive entries, and
// never nil) when nothing is active, so the default-safe baseline serializes
// as an explicitly empty JSON list ([]) rather than null.
func boundaryWeakenings(featureArgs []string, mounts []MountPosture) []BoundaryWeakening {
	weakenings := []BoundaryWeakening{}
	if networkPosture(featureArgs).Weakened {
		weakenings = append(weakenings, hostNetworkBoundaryWeakening())
	}
	weakenings = append(weakenings, addDirWeakenings(mounts)...)
	return append(weakenings, hostContentWeakenings(mounts)...)
}

// hostNetworkBoundaryWeakening is the --host-network entry, shared by the
// planned (boundaryWeakenings) and observed (deriveObservedPosture) derivations
// so the two can never word it differently.
func hostNetworkBoundaryWeakening() BoundaryWeakening {
	return BoundaryWeakening{
		Option: "--host-network",
		Active: true,
		Effect: "the container joins the host network namespace instead of an isolated bridge network",
	}
}

// addDirWeakenings reports one --add-dir BoundaryWeakening per added-dir mount
// in mounts, in mount order. It is the single builder both boundaryWeakenings
// (planned) and deriveObservedPosture (observed) call, so a planned audit and
// an audit of the container that launch produced agree entry for entry. The
// access mode is read from the mount itself (rw/ro) rather than assumed.
func addDirWeakenings(mounts []MountPosture) []BoundaryWeakening {
	var out []BoundaryWeakening
	for _, m := range mounts {
		if m.Kind != MountKindAddedDir {
			continue
		}
		mode := "read-write"
		if m.ReadOnly {
			mode = "read-only"
		}
		out = append(out, BoundaryWeakening{
			Option:        "--add-dir",
			Active:        true,
			Effect:        "a host directory outside the repo scope is bind-mounted " + mode + " into the container, so the agent can reach everything in it",
			HostPath:      m.Source,
			ContainerPath: m.Destination,
		})
	}
	return out
}

// sandboxEnvForwardOption is the BoundaryWeakening.Option of a configured
// sandboxEnv.forward entry.
const sandboxEnvForwardOption = sandboxEnvForwardKey

// configuredForwardWeakenings reports one BoundaryWeakening per
// sandboxEnv.forward name that is actually forwarded to agent and that the
// built-in set alone would not forward to it (#1016), in config order. A name
// that is unset or empty on the host is not forwarded, so it adds nothing
// (forwardedEnvVars lists only what would really be forwarded), and a built-in
// name already forwarded to this agent by default widens nothing. Returns
// nil when there is none, for the caller to append onto boundaryWeakenings'
// non-nil base.
func configuredForwardWeakenings(agent string, secrets secretEnvSet) []BoundaryWeakening {
	builtin := builtinSecretEnvSet().forwardNames(agent)
	var weakenings []BoundaryWeakening
	for _, name := range secrets.configuredNames() {
		if slices.Contains(builtin, name) || os.Getenv(name) == "" {
			continue
		}
		weakenings = append(weakenings, BoundaryWeakening{
			Option: sandboxEnvForwardOption,
			Active: true,
			Effect: fmt.Sprintf("host env var %s is forwarded into every agent exec session (user config %s)", name, sandboxEnvForwardKey),
		})
	}
	return weakenings
}

// dindSourceForOpts attributes dindOn's decision to its input, mirroring
// ResolveDind's own precedence: an explicit --dind flag wins the "flag"
// attribution over the repo config fallback.
func dindSourceForOpts(opts Options) string {
	if opts.Dind {
		return DindSourceFlag
	}
	return DindSourceConfig
}

// dindPosture classifies dindOn (already resolved by resolveDindForHost)
// into its own "Nested Docker (sysbox-isolated)" report section — runtime
// and storage-volume attribution mirror exactly what assembleRunArgs would
// append (scope.DindVolumeName, "--runtime=sysbox-runc") for this launch.
//
// platformDegraded distinguishes the two ways dind can be off (#962): a
// launch that never asked for it (DindSourceOff) and one that asked but
// runs on a host where sysbox-runc can never exist
// (DindSourcePlatformUnsupported). Collapsing the second into the first
// would leave a macOS user auditing a dind repo unable to tell "off because
// nobody asked" from "off because this host cannot run it" — and only the
// latter explains why Testcontainers will fail inside the sandbox. Runtime
// and StorageVolume stay empty in both off states: a degraded launch
// applies neither.
func dindPosture(dindOn, platformDegraded bool, opts Options, scope Scope) DindPosture {
	if !dindOn {
		if platformDegraded {
			return DindPosture{
				Enabled: false,
				Source:  DindSourcePlatformUnsupported,
				Note: fmt.Sprintf("nested Docker was requested (%s) but is unavailable on %s: sysbox-runc is a Linux-only OCI runtime and cannot be registered with Docker Desktop's VM. The sandbox launches without it.",
					dindSourceForOpts(opts), dindHostLabel()),
			}
		}
		return DindPosture{Enabled: false, Source: DindSourceOff}
	}
	return DindPosture{
		Enabled:       true,
		Source:        dindSourceForOpts(opts),
		Runtime:       "sysbox-runc",
		StorageVolume: scope.DindVolumeName,
		Note:          "nested Docker runs under the sysbox-runc OCI runtime, isolated from the host Docker daemon and never touching the host's own container runtime.",
	}
}

// credentialStatusText renders c's three-state probe result plus its
// staged/applicable annotation for WriteText's "Credential sources" section:
// "present, staged" when it is actually mounted for this launch; "present,
// not staged (not applicable to <agent>)" when the host file exists but the
// mount plan never stages this credential type for agent; "absent" for a
// plain-missing file; and "unreadable/error" for a probe failure distinct
// from absence (a directory in place, a stat error, or any other
// non-regular-file state). Probe is a plain string, not a compiler-enforced
// enum, so an unrecognized value (e.g. a future probe state added without
// updating this switch, or a test literal with a typo'd Probe) renders as a
// visibly distinct "unknown probe state" — never silently collapsed into the
// most reassuring "absent" text.
func credentialStatusText(c CredentialSource, agent string) string {
	switch c.Probe {
	case CredentialProbeMissing:
		return "absent"
	case CredentialProbeError:
		return "unreadable/error"
	case CredentialProbePresent:
		if c.Staged {
			return "present, staged"
		}
		if !c.Applicable {
			return fmt.Sprintf("present, not staged (not applicable to %s)", agent)
		}
		return "present, not staged"
	default:
		return fmt.Sprintf("unknown probe state %q", c.Probe)
	}
}

// -- WriteText ---------------------------------------------------------

// WriteText renders p as the `cenci audit` human-readable report: every
// Posture field in a fixed, human-scannable order, with a clearly
// demarcated, visually-marked "Boundary weakenings" section and a
// SEPARATE "Nested Docker (sysbox-isolated)" section (dind is never listed
// under "Boundary weakenings" — see DindPosture's doc comment). Like
// Diagnose's report, WriteText never prints a credential/secret VALUE —
// only what Posture itself carries (names, sources, present/absent status).
func (p Posture) WriteText(w io.Writer) error {
	bw := bufio.NewWriter(w)

	_, _ = fmt.Fprintf(bw, "cenci audit: agent=%s scope=%s basis=%s", p.Agent, p.Scope, p.Basis)
	if p.RepoRoot != "" {
		_, _ = fmt.Fprintf(bw, " repoRoot=%s", p.RepoRoot)
	}
	_, _ = fmt.Fprintln(bw)
	_, _ = fmt.Fprintln(bw)

	if p.InspectWarning != "" {
		_, _ = fmt.Fprintln(bw, "⚠ Inspect warning: the running container's actual posture could not be fully verified.")
		_, _ = fmt.Fprintf(bw, "  %s\n\n", p.InspectWarning)
	}

	_, _ = fmt.Fprintf(bw, "Image: %s (%s)\n", p.Image.Reference, p.Image.Type)
	p.AgentVersion.writeText(bw)
	_, _ = fmt.Fprintf(bw, "Workspace: %s -> %s\n", p.Workspace.HostPath, p.Workspace.ContainerPath)
	_, _ = fmt.Fprintf(bw, "Network: %s (weakened=%t)\n", p.Network.Mode, p.Network.Weakened)
	_, _ = fmt.Fprintf(bw, "Reseed creds: %t", p.ReseedCreds)
	if p.Basis == PostureBasisRunning {
		_, _ = fmt.Fprint(bw, " (next-exec — not observed from the running container)")
	}
	_, _ = fmt.Fprintln(bw)

	_, _ = fmt.Fprintln(bw, "\nMounts:")
	if len(p.Mounts) == 0 {
		_, _ = fmt.Fprintln(bw, "  (none)")
	}
	for _, m := range p.Mounts {
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		_, _ = fmt.Fprintf(bw, "  [%s] %s -> %s (%s)\n", m.Kind, m.Source, m.Destination, mode)
	}

	p.HostContent.writeText(bw)
	p.Preferences.writeText(bw)
	_, _ = fmt.Fprintln(bw, "\nVolumes:")
	if len(p.Volumes) == 0 {
		_, _ = fmt.Fprintln(bw, "  (none)")
	}
	for _, v := range p.Volumes {
		_, _ = fmt.Fprintf(bw, "  [%s] %s\n", v.Kind, v.Name)
	}

	_, _ = fmt.Fprintln(bw, "\nEnv (create-time, names only — values are never shown):")
	if len(p.Env) == 0 {
		_, _ = fmt.Fprintln(bw, "  (none)")
	}
	for _, e := range p.Env {
		secretMark := ""
		if e.Secret {
			secretMark = " (secret)"
		}
		_, _ = fmt.Fprintf(bw, "  %s%s\n", e.Name, secretMark)
	}

	_, _ = fmt.Fprintln(bw, "\nForwarded exec env (per-exec, names only — values are never shown):")
	if p.Basis == PostureBasisRunning {
		_, _ = fmt.Fprintln(bw, "  (next-exec — not observed from the running container)")
	}
	if len(p.ForwardedEnv) == 0 {
		_, _ = fmt.Fprintln(bw, "  (none)")
	}
	for _, e := range p.ForwardedEnv {
		secretMark := ""
		if e.Secret {
			secretMark = " (secret)"
		}
		_, _ = fmt.Fprintf(bw, "  %s%s\n", e.Name, secretMark)
	}

	_, _ = fmt.Fprintln(bw, "\nCredential sources:")
	for _, c := range p.CredentialSources {
		_, _ = fmt.Fprintf(bw, "  %s: %s (%s)\n", c.Type, c.HostPath, credentialStatusText(c, p.Agent))
	}
	if p.AzureContainerStaging != "" {
		_, _ = fmt.Fprintf(bw, "  azure staging (running container): %s\n", p.AzureContainerStaging)
	}
	decisionLabel := "azure staging"
	if p.Basis == PostureBasisRunning {
		decisionLabel = "azure staging (next launch)"
	}
	p.AzureCredentials.writeText(bw, decisionLabel)

	_, _ = fmt.Fprintln(bw, "\nNested Docker (sysbox-isolated):")
	_, _ = fmt.Fprintf(bw, "  enabled: %t\n", p.Dind.Enabled)
	_, _ = fmt.Fprintf(bw, "  source: %s\n", p.Dind.Source)
	if p.Dind.Enabled {
		_, _ = fmt.Fprintf(bw, "  runtime: %s\n", p.Dind.Runtime)
		_, _ = fmt.Fprintf(bw, "  storage volume: %s\n", p.Dind.StorageVolume)
	}
	if p.Dind.Note != "" {
		_, _ = fmt.Fprintf(bw, "  note: %s\n", p.Dind.Note)
	}

	if len(p.BoundaryWeakenings) == 0 {
		switch {
		case p.InspectWarning != "":
			_, _ = fmt.Fprintln(bw, "\nBoundary weakenings: unknown — the running container's actual posture could not be verified; see the inspect warning above.")
		case p.Dind.Source == DindSourceUnknown:
			// The dind state alone is indeterminate here (the inspect call
			// itself succeeded, so InspectWarning is empty) — it must not
			// co-occur with the reassuring "default-safe baseline" claim
			// either (#598/#627).
			_, _ = fmt.Fprintln(bw, "\nBoundary weakenings: unknown — the running container's nested-Docker state could not be determined; see the Nested Docker section above.")
		default:
			_, _ = fmt.Fprintln(bw, "\nBoundary weakenings: none (default-safe baseline)")
		}
	} else {
		_, _ = fmt.Fprintln(bw, "\n⚠ Boundary weakenings (opt-in, reduces isolation):")
		for _, bwk := range p.BoundaryWeakenings {
			if bwk.HostPath != "" {
				// --add-dir (#737): name the mount the entry describes.
				_, _ = fmt.Fprintf(bw, "  %s active=%t: %s -> %s: %s\n", bwk.Option, bwk.Active, bwk.HostPath, bwk.ContainerPath, bwk.Effect)
				continue
			}
			_, _ = fmt.Fprintf(bw, "  %s active=%t: %s\n", bwk.Option, bwk.Active, bwk.Effect)
		}
	}

	return bw.Flush()
}

// -- cenciWiringReadOnly -----------------------------------------------

// cenciWiringReadOnly is Audit's read-only counterpart to
// resolveCenciWiring (launch.go): it probes whether the cenci bin + host
// socket dir + a live event socket would be wired into a new launch, using
// only resolveHostBinary, ipc.DefaultSocketDir, and isSocket — the same
// building blocks resolveCenciWiring itself uses for everything except the
// daemon-start fallback. It must NEVER call daemon.EnsureRunning(): Audit
// is a read-only report and must not start the daemon as a side effect of
// running it.
func cenciWiringReadOnly() (cenciBin, socketDir string, available bool) {
	cenciBin, err := resolveHostBinary("cenci")
	if err != nil {
		// Not on PATH (dev build): the running executable itself is what
		// resolveCenciWiring would mount in this case.
		self, selfErr := os.Executable()
		if selfErr != nil {
			return "", "", false
		}
		if resolved, evalErr := filepath.EvalSymlinks(self); evalErr == nil {
			self = resolved
		}
		cenciBin = self
	}

	socketDir, dirErr := ipc.DefaultSocketDir()
	if dirErr != nil {
		return cenciBin, "", false
	}

	if !isSocket(ipc.DefaultEventSocketPath()) {
		return cenciBin, socketDir, false
	}
	return cenciBin, socketDir, true
}
