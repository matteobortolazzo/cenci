package launcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/daemon"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/errcode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// Options are the launch parameters `cenci open` collects: which agent and
// model to run, the instance name (empty = not given), attach/isolation
// modifiers, the raw --add-dir host paths (resolved and validated by
// resolveAddDirs, #737), and the verbatim passthrough args for the agent CLI.
type Options struct {
	Agent       string
	Model       string
	Name        string
	Shell       bool
	Dind        bool
	NoDind      bool
	HostNetwork bool
	ReseedCreds bool
	AddDirs     []string
	AgentArgs   []string
}

// UsageError marks an input-validation failure the caller should surface as
// a usage error (exit 2 per docs/cli-conventions.md) rather than a runtime
// failure.
type UsageError struct {
	msg string
}

func (e *UsageError) Error() string { return e.msg }

// usageErrorf builds a UsageError.
func usageErrorf(format string, args ...any) error {
	return &UsageError{msg: fmt.Sprintf(format, args...)}
}

// IsUsage reports whether err is (or wraps) a UsageError.
func IsUsage(err error) bool {
	var ue *UsageError
	return errors.As(err, &ue)
}

// cenciSocketMountDest is the container-side mount point for the host socket
// directory (matches the 'dev' user's uid 1000, so its XDG_RUNTIME_DIR lands
// here regardless of the host uid). It also doubles as the value of the
// CENCI_SOCKET_DIR env forwarded into the container, so the container's own
// cenci resolves its tier-1 override verbatim onto exactly this mount.
const cenciSocketMountDest = "/run/user/1000/cenci"

// readyPollInterval is the wait_until_ready poll cadence; a package var so
// tests can shrink the 600-poll (60s) budget.
var readyPollInterval = 100 * time.Millisecond

var exactSemverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// readyPollAttempts is the wait_until_ready poll budget (600 × 100ms = 60s).
const readyPollAttempts = 600

// execAttach is the final interactive handoff: replace this process with the
// container runtime CLI so it owns the TTY, signals, and resize handling
// exactly as if the user had run docker/podman directly, and its exit code
// propagates natively. A seam (package var) so black-box tests with a fake
// runtime still exercise the real exec path.
var execAttach = func(path string, argv, env []string) error {
	return syscall.Exec(path, argv, env)
}

// setPaneOption is the seam through which a launch records pane-scoped user
// options (@cenci-launch-id, @cenci-container, @cenci-runtime) on its own pane
// via the pane's own socket (#1252). A package var so launcher tests never
// reach a real tmux server.
var setPaneOption = tmux.SetPaneOption

// dryRunLaunchIDValue is the fixed stand-in `cenci open --dry-run` shows for
// the per-launch ID, so its output stays deterministic and the random value
// never appears in it (#1252).
const dryRunLaunchIDValue = "<generated-per-launch>"

// tagRuntimeSupported reports whether runtime is one @cenci-runtime may name:
// the closed set docker/podman, validated when the option is written.
func tagRuntimeSupported(runtime string) bool {
	return sandbox.ValidLaunchRuntime(runtime)
}

// launchTagContext selects launches that can be tracked by a launch ID.
// A Herdr Core terminal outside tmux needs only the container-side identity.
// An enclosing tmux pane takes precedence and must be tagged successfully.
func (e *Engine) launchTagContext() (socket, pane string, ok bool) {
	if !tagRuntimeSupported(e.Runtime) {
		return "", "", false
	}
	if herdr.InTerminal() {
		return "", "", true
	}
	socket, pane = hostTmuxSocket(), os.Getenv("TMUX_PANE")
	if !sandbox.ValidSocketPath(socket) || !sandbox.ValidPaneID(pane) {
		return "", "", false
	}
	return socket, pane, true
}

// withLaunchEnv returns execEnvArgs plus the three launch-triple "-e" pairs —
// CENCI_LAUNCH_ID, CENCI_SANDBOX_CONTAINER and CENCI_SANDBOX_RUNTIME (#1292) —
// without modifying execEnvArgs. They are only ever added together: the ID is
// the identity the reaper and `cenci pipeline label` act on, and the container
// and runtime are what a later probe needs to find that launch's processes.
func withLaunchEnv(execEnvArgs []string, id, container, runtime string) []string {
	return append(slices.Clone(execEnvArgs),
		"-e", sandbox.LaunchIDEnvName+"="+id,
		"-e", sandbox.SandboxContainerEnvName+"="+container,
		"-e", sandbox.SandboxRuntimeEnvName+"="+runtime,
	)
}

// tagLaunchPane gives each tracked attach its own launch ID, container and
// runtime for the pipeline's process probe. A Herdr launch has no tmux pane
// for the orphan reaper to track. On tmux all three pane options must be set
// before the exec gets its identity. Writing the ID last preserves the previous
// launch's ID if either of the other writes fails (#1252, #1292).
func (e *Engine) tagLaunchPane(container string) []string {
	if !tagRuntimeSupported(e.Runtime) {
		return nil
	}
	socket, pane, ok := e.launchTagContext()
	if !ok {
		_, _ = fmt.Fprintln(e.Stderr, "Warning: not running inside a usable tmux pane ($TMUX/$TMUX_PANE); this session's orphans will be reaped by tmux pane liveness only.")
		return nil
	}
	id, err := sandbox.NewLaunchID()
	if err != nil {
		_, _ = fmt.Fprintf(e.Stderr, "Warning: could not generate a launch ID (%q); this session has no per-launch identity.\n", err.Error())
		return nil
	}
	if pane == "" {
		return withLaunchEnv(nil, id, container, e.Runtime)
	}
	for _, opt := range []struct{ key, value string }{
		{sandbox.PaneOptionContainer, container},
		{sandbox.PaneOptionRuntime, e.Runtime},
		{sandbox.PaneOptionLaunchID, id},
	} {
		if err := setPaneOption(socket, pane, opt.key, opt.value); err != nil {
			_, _ = fmt.Fprintf(e.Stderr, "Warning: could not record %s on tmux pane %s (%q; pane options need tmux 3.0+); this session's orphans will be reaped by tmux pane liveness only.\n", opt.key, pane, err.Error())
			return nil
		}
	}
	return withLaunchEnv(nil, id, container, e.Runtime)
}

// ValidateAgent checks the agent value the way cenci-sand does, as a usage
// error. Exported so callers can validate before building an Engine.
func ValidateAgent(agent string) error {
	switch agent {
	case "claude", "codex", "opencode":
		return nil
	}
	return usageErrorf("unknown agent %q. Valid agents: claude, codex, opencode.", agent)
}

// ValidateActiveAgent also refuses paused clients on launch/update paths.
// ValidateAgent remains available for read-only and legacy-resource operations.
func ValidateActiveAgent(agent string) error {
	if err := ValidateAgent(agent); err != nil {
		return err
	}
	if reason := sandbox.AgentDisabledReason(agent); reason != "" {
		return usageErrorf("%s", reason)
	}
	return nil
}

// IsExactSemver rejects npm tags and ranges while allowing exact stable and
// prerelease versions for controlled rollout or rollback.
func IsExactSemver(version string) bool {
	return exactSemverPattern.MatchString(version)
}

// DefaultModel returns the per-agent model default applied when neither a
// shortcut nor an explicit --model chose one. OpenCode has no cenci-side
// default: its permissions are config-driven with no --model equivalent to
// force, so a bare `opencode` launch never forwards --model unless the
// caller explicitly passed one.
func DefaultModel(agent string) string {
	switch agent {
	case "codex":
		return "gpt-6.1-terra"
	case "opencode":
		return ""
	}
	return "sonnet"
}

// launchCtx is the shared preamble both Launch and DryRun resolve before
// they can branch/build: agent/model defaults, cwd/home, the computed scope,
// and the dind decision. Extracted (ticket #620) so scope/dind/runtime
// resolution/preflight can never drift between a real launch and its dry-run
// preview.
type launchCtx struct {
	Profile hostProfile
	Agent   string
	Model   string
	Home    string
	Scope   Scope
	DindOn  bool
	AzureOn bool
	Plugins []string
	// Limits is the parsed sandbox.memoryLimit/pidsLimit configuration (#1216).
	// Only the config is resolved here; the runtime's total memory is queried
	// later, in planArgvs' create branch, so an attach never depends on it.
	Limits workloadLimits
	// Secrets is the resolved secret env-name set (names only, never values):
	// the built-in names merged with the user's sandboxEnv.forward (#1016),
	// loaded once here so forwarding (assembleExecEnv), classification and
	// dry-run redaction share one set (#1201).
	Secrets secretEnvSet
	// AddDirs is the resolved, validated --add-dir set (#737): host paths
	// bound read-write at /repos/<slug>. Resolved once here so the create
	// argv, the forwarded agent flags and the reuse check share one answer.
	AddDirs []addDirMount
}

// resolveLaunchContext resolves the shared preamble: agent/model
// defaults+validation, cwd/home, ComputeScope, resolveDindForHost
// (ResolveDind's flag/config decision plus the macOS platform gate — a
// UsageError on conflicting/misplaced --dind flags), container-runtime
// resolution (mutates e.Runtime only when unset — docker-first under dind,
// else podman-first), and dindPreflight when dind is on. The sandbox.plugins,
// sandbox.azure and sandbox.memoryLimit/pidsLimit config reads, the --add-dir
// resolution (resolveAddDirs, #737), and the user fleet config's
// sandboxEnv.forward read (loadSecretEnvSet, #1016), happen before runtime
// resolution, so a malformed value or a rejected path makes no runtime call. A
// configured forward name that is unset or empty on the host prints one
// warning (warnUnsetForwardNames), and an unreadable planning.attended prints
// one more (warnAttendedConfigUnreadable, #1464), as the last steps, so Launch
// and DryRun each warn exactly once. Both Launch and DryRun call this so their failure modes
// for these steps can never diverge.
func (e *Engine) resolveLaunchContext(opts Options) (launchCtx, error) {
	agent := opts.Agent
	if agent == "" {
		agent = "claude"
	}
	if err := ValidateActiveAgent(agent); err != nil {
		return launchCtx{}, err
	}
	model := opts.Model
	if model == "" {
		model = DefaultModel(agent)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return launchCtx{}, fmt.Errorf("cannot determine working directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return launchCtx{}, fmt.Errorf("cannot determine home directory: %w", err)
	}
	scope := ComputeScope(agent, opts.Name, cwd, home)

	// The host-platform gate runs before runtime resolution on purpose: a
	// launch degraded off dind has no reason to prefer Docker, so it must
	// fall through to the normal podman-first ContainerRuntime() below
	// exactly like any other non-dind launch (#962).
	dindOn, dindDegraded, err := resolveDindForHost(opts, scope)
	if err != nil {
		return launchCtx{}, err
	}
	if dindDegraded {
		e.warnDindPlatformUnsupported()
	}

	// Resolved AFTER resolveDindForHost (so dind's error messages keep
	// priority on a file malformed for both keys) and BEFORE container-runtime
	// resolution (#1002). Unconditional — unlike dind's --no-dind escape
	// hatch, there is no "--no-plugins" flag that skips this read, so a
	// malformed sandbox.plugins key hard-fails the launch even when --no-dind
	// routed around dind's own config read (#632's escape hatch narrows here).
	plugins, err := ResolveSandboxPlugins(scope)
	if err != nil {
		return launchCtx{}, err
	}

	// Resolved alongside dind/plugins and subject to the same fail-closed rule
	// (#632): a malformed "sandbox.azure" hard-fails the launch rather than
	// silently resolving to "no Azure credentials staged", which inside the
	// sandbox would look like a broken `az login` rather than a config error.
	azureOn, err := ResolveAzure(scope)
	if err != nil {
		return launchCtx{}, err
	}

	// Parsed on every path, before runtime resolution, with the same fail-
	// closed rule (#632, #1216): a malformed "sandbox.memoryLimit"/
	// "sandbox.pidsLimit" hard-fails the launch (create, attach and --dry-run
	// alike) before any runtime call, rather than silently launching with a
	// default limit. Only the config is read here; the default memory limit's
	// runtime query is deferred to planArgvs' create branch.
	limits, err := ResolveWorkloadLimits(scope)
	if err != nil {
		return launchCtx{}, err
	}

	// Resolved after the config reads above (so dind/plugins/limits errors keep
	// their priority) and before runtime resolution: a rejected --add-dir is a
	// usage error that makes no runtime call (#737).
	addDirs, err := resolveAddDirs(opts.AddDirs, scope, home)
	if err != nil {
		return launchCtx{}, err
	}

	// The user-scoped sandboxEnv.forward allowlist (#1016), read from the fleet
	// config rather than the repo's (a repo-committed list would arrive via PR).
	// Same fail-closed rule: a malformed list hard-fails create, attach and
	// --dry-run alike before any runtime call, never a launch that silently
	// drops it. After the repo-config reads so their usage errors keep priority.
	secrets, err := loadSecretEnvSet()
	if err != nil {
		return launchCtx{}, err
	}
	profile, err := resolveHostProfile(agent, scope, home)
	if err != nil {
		return launchCtx{}, err
	}
	if err := profile.rejectWritableOverlaps(addDirs); err != nil {
		return launchCtx{}, err
	}
	if profile.preferences.Source != "" && opts.Model == "" {
		model = ""
	}

	if e.Runtime == "" {
		e.Runtime, err = preferredRuntime(dindOn)
		if err != nil {
			return launchCtx{}, err
		}
	}
	if dindOn {
		if err := e.dindPreflight(); err != nil {
			return launchCtx{}, err
		}
	}

	ctx := launchCtx{Agent: agent, Model: model, Home: home, Scope: scope, DindOn: dindOn, AzureOn: azureOn, Plugins: plugins, Limits: limits, Secrets: secrets, AddDirs: addDirs}
	ctx.Profile = profile
	e.warnUnsetForwardNames(ctx)
	e.warnAttendedConfigUnreadable()
	return ctx, nil
}

// warnAttendedConfigUnreadable prints one stderr line when the fleet config's
// planning.attended cannot be read (#1464), so the user knows why the session
// is forwarded CENCI_ATTENDED=0 with origin config-unreadable (and so counts as
// unattended) instead of their configured posture. Never fatal: the launch
// carries on with the restrictive fallback. Silent when CENCI_ATTENDED is
// pinned, because the config is then never consulted.
func (e *Engine) warnAttendedConfigUnreadable() {
	if _, _, err := resolveAttendedFlag(); err != nil {
		_, _ = fmt.Fprintf(e.Stderr, "Warning: cannot read planning.attended from the fleet config (%v); this session is forwarded %s=%s and counts as unattended\n", err, attendedEnvName, attendedOff)
	}
}

// warnUnsetForwardNames prints one stderr line per sandboxEnv.forward name that
// is unset or empty in this environment (#1016): it is not forwarded
// (appendSecretEnvPassthrough forwards only a set, non-empty variable), so the
// user is told why the agent will not see it instead of finding out from an
// in-container failure. Never fatal — host state at exec time wins — and it
// prints names only. Only names the user listed are warned about: an unset
// built-in key (CONTEXT7_API_KEY and friends) the user never asked for stays
// silent, as it always has.
func (e *Engine) warnUnsetForwardNames(ctx launchCtx) {
	for _, name := range ctx.Secrets.configuredNames() {
		if os.Getenv(name) == "" {
			_, _ = fmt.Fprintf(e.Stderr, "Warning: %s is listed in %s but is unset or empty in this environment; not forwarding it\n", name, sandboxEnvForwardKey)
		}
	}
}

// planArgvs performs the read-only container-disposition probing
// (containerRunning + containerHasSharedAgentMount) and returns the create
// and attach argvs plus whether a real launch would attach to an existing
// container instead of creating one. Both Launch and DryRun call this so the
// running/compatible/incompatible branch decision and both argvs can never
// drift between a real launch and its preview:
//
//   - running + compatible (has the shared read-only agent-CLI mount):
//     the container's reuse posture (host-socket exposure, DinD-mode
//     derived from its create-time signals) is inspected before
//     attaching; a host Docker/Podman socket mount, an ambiguous
//     `cenci-sand.dind` label, or a DinD-mode mismatch against the
//     requested launch all reject with a plain error (ticket #628), and so
//     does an added-dir set (the container's /repos/ mounts, #737) that
//     differs from the requested --add-dir set in either direction.
//     Otherwise a best-effort limits drift warning is printed
//     (warnLimitsDrift, #1216) and attaching=true, createArgv=nil — a real
//     launch only attaches, never creates.
//   - running + incompatible (predates the shared read-only agent-CLI
//     mount): the same hard error Launch has always returned.
//   - not running: the limit flags are resolved first (limitRunArgs — the only
//     step that may query the runtime, for the default memory limit; its
//     LIMITS-001 error propagates unchanged), then createArgv is built via
//     buildRunArgv (credential validation included — its hard error
//     propagates unchanged), attaching=false. With --add-dir, scanOtherSandboxes
//     then refuses a directory strictly inside another running sandbox's
//     read-write mount (#1460), after the errors above so they keep their
//     priority; it is the only extra runtime call a launch with --add-dir makes
//     here, a launch without the flag makes none, and DryRun refuses exactly as a
//     real launch does. The attach branch above runs no scan.
//
// attachArgv is always built (buildAgentExecArgv cannot fail)
// since both branches need it: Launch's runAgent rebuilds it from the same
// inputs, and DryRun always previews it.
//
// A containerRunning/containerHasSharedAgentMount probe failure (e.g. the
// container runtime daemon is unreachable) is returned unchanged, exactly as
// Launch has always propagated it — DryRun must fail the same way a real
// launch would rather than silently assuming "not running".
func (e *Engine) planArgvs(ctx launchCtx, opts Options, cenciBin, socketDir string, cenciAvailable bool) (createArgv, attachArgv []string, attaching bool, err error) {
	agentCmdArgs := agentCmdArgsFor(ctx)
	execEnvArgs := assembleExecEnv(ctx.Agent, ctx.Secrets)
	// Show the launch ID placeholder (and the container and runtime next to it,
	// which are deterministic) only where a real launch would forward a launch
	// identity; the random value is never generated here.
	if _, _, ok := e.launchTagContext(); ok {
		execEnvArgs = withLaunchEnv(execEnvArgs, dryRunLaunchIDValue, ctx.Scope.ContainerName, e.Runtime)
	}
	attachArgv = buildAgentExecArgv(ctx.Scope.ContainerName, ctx.Agent, agentCmdArgs, execEnvArgs, opts)

	if err := e.checkProfileWriters(ctx.Profile); err != nil {
		return nil, nil, false, err
	}

	running, err := e.containerRunning(ctx.Scope.ContainerName)
	if err != nil {
		return nil, nil, false, err
	}
	if running {
		compatible, err := e.containerHasSharedAgentMount(ctx.Scope.ContainerName, ctx.Agent)
		if err != nil {
			return nil, nil, false, err
		}
		if !compatible {
			return nil, nil, false, fmt.Errorf("running container '%s' predates shared read-only agent CLIs; run 'cenci sandbox stop %s', then relaunch", ctx.Scope.ContainerName, ctx.Scope.ContainerName)
		}

		posture, err := e.inspectReusePosture(ctx.Scope.ContainerName)
		if err != nil {
			return nil, nil, false, err
		}
		if mountExposesHostSocket(posture.Mounts) {
			return nil, nil, false, fmt.Errorf("running container '%s' exposes a host Docker/Podman socket; run 'cenci sandbox stop %s', then relaunch", ctx.Scope.ContainerName, ctx.Scope.ContainerName)
		}
		derived := deriveDindPosture(posture)
		switch {
		case derived == dindUnknown:
			return nil, nil, false, fmt.Errorf("running container '%s' has an ambiguous DinD posture (unrecognized cenci-sand.dind label); run 'cenci sandbox stop %s', then relaunch", ctx.Scope.ContainerName, ctx.Scope.ContainerName)
		case derived == dindOn && !ctx.DindOn:
			return nil, nil, false, fmt.Errorf("running container '%s' was created with --dind; run 'cenci sandbox stop %s', then relaunch", ctx.Scope.ContainerName, ctx.Scope.ContainerName)
		case derived == dindOff && ctx.DindOn:
			return nil, nil, false, fmt.Errorf("running container '%s' was created without --dind; run 'cenci sandbox stop %s', then relaunch", ctx.Scope.ContainerName, ctx.Scope.ContainerName)
		}

		// Mounts are fixed for a container's lifetime, so the requested
		// --add-dir set must equal the one the container was created with, in
		// both directions: attaching with a missing dir would hide a path the
		// agent was told about, and attaching with an unrequested one would
		// silently keep a writable host mount nobody asked for (#737).
		if !sameAddDirSet(ctx.AddDirs, posture.Mounts) {
			return nil, nil, false, fmt.Errorf("running container '%s' was created with a different --add-dir set; run 'cenci sandbox stop %s', then relaunch", ctx.Scope.ContainerName, ctx.Scope.ContainerName)
		}
		if err := e.checkHostContentReuse(ctx, posture.Mounts); err != nil {
			return nil, nil, false, err
		}

		e.warnLimitsDrift(ctx)
		return nil, attachArgv, true, nil
	}

	// The only place the runtime is queried for the default memory limit
	// (limitRunArgs): an attach never reaches here, so it cannot fail because
	// of limit resolution (#1216).
	limitArgs, err := e.limitRunArgs(ctx.Limits)
	if err != nil {
		return nil, nil, false, err
	}
	limitArgs = append(limitArgs, ctx.Profile.createArgs(e.Runtime)...)
	createArgv, err = e.buildRunArgv(ctx.Agent, cenciBin, socketDir, cenciAvailable, ctx.Scope, opts, ctx.Home, ctx.DindOn, ctx.AzureOn, ctx.Plugins, ctx.AddDirs, limitArgs)
	if err != nil {
		return nil, nil, false, err
	}
	// After buildRunArgv, so the limit and credential errors keep their priority.
	// Only a launch with --add-dir lists and inspects other sandboxes (#1460).
	if len(ctx.AddDirs) > 0 {
		if err := e.scanOtherSandboxes(ctx.AddDirs); err != nil {
			return nil, nil, false, err
		}
	}
	return createArgv, attachArgv, false, nil
}

// Launch runs the interactive path: scope the launch, make sure the image
// exists, wire cenci, then attach to a running container or create a
// detached one and attach into it. On success it does not return — the final
// attach execs the container runtime in place of this process.
func (e *Engine) Launch(opts Options) error {
	ctx, err := e.resolveLaunchContext(opts)
	if err != nil {
		return err
	}

	if err := e.EnsureImage(ctx.Scope); err != nil {
		return err
	}

	// Hoisted ahead of EnsureAgentVolume (ticket #710): a running scoped
	// container keeps its started-with agent version regardless, so the
	// staleness-refresh branch inside EnsureAgentVolume must be skipped
	// entirely on the attach path — an attach must stay instant. This is a
	// deliberate ordering change (watch/docs/test-strategy.md #620): a
	// containerRunning (`ps`) probe failure now aborts the launch BEFORE the
	// agent-volume bootstrap/refresh probe ever runs, not after it as before
	// this ticket. planArgvs keeps its own separate containerRunning call
	// below so it stays pure and DryRun can keep reusing it unchanged.
	running, err := e.containerRunning(ctx.Scope.ContainerName)
	if err != nil {
		return err
	}
	if err := e.EnsureAgentVolume(ctx.Agent, running); err != nil {
		return err
	}

	// The selected agent is already present in its global shared volume; no
	// executable is sourced from the host or credential-bearing home volume.
	// Credentials are still staged from the host.
	cenciBin, socketDir, cenciAvailable := e.resolveCenciWiring()

	agentCmdArgs := agentCmdArgsFor(ctx)

	// Provider API keys are forwarded per-exec only (never baked into the
	// container-lifetime create-time env/PID-1 environ), and scoped to the
	// agent that can use them: OpenCode reads ANTHROPIC_API_KEY/
	// OPENAI_API_KEY natively, Codex only OPENAI_API_KEY, and Claude neither
	// (#490); CONTEXT7_API_KEY goes to every agent, and so does every name the
	// user lists in sandboxEnv.forward (#1016, also per-exec only). The scoping
	// lives in the resolved secret set (secretenv.go).
	execEnvArgs := assembleExecEnv(ctx.Agent, ctx.Secrets)

	// Printed before the create/attach decision below whenever the resolved
	// plugin list differs from the default pair — never printed for the
	// common default-pair case, and never on --dry-run (DryRun never calls
	// Launch, Q&A #3).
	e.maybePrintSandboxPluginsNote(ctx.Plugins)

	// The disposition decision (attach vs create), the incompatible hard
	// error, and both argvs come from the shared planArgvs helper so they can
	// never drift from DryRun's preview of the same decision.
	createArgv, _, attaching, err := e.planArgvs(ctx, opts, cenciBin, socketDir, cenciAvailable)
	if err != nil {
		return err
	}

	if attaching {
		// Attach to an already-running container: its mounts are fixed for
		// its whole lifetime, so only warn about missing cenci wiring (#195)
		// and wait for the async entrypoint when the lifecycle label says we
		// created it detached.
		if err := e.warnIfUnwired(ctx.Scope.ContainerName, cenciAvailable, socketDir); err != nil {
			return err
		}
		e.warnSandboxPluginsDrift(ctx)
		label, err := e.lifecycleLabel(ctx.Scope.ContainerName)
		if err != nil {
			return err
		}
		if label == "detached" {
			if err := e.waitUntilReady(ctx.Scope); err != nil {
				return err
			}
		}
		e.warnDockerdStartupFailure(ctx)
		if err := e.activateHostProfile(ctx); err != nil {
			return err
		}
		if ctx.Agent == "codex" && !opts.Shell {
			// An immediate resume must not race the daemon's asynchronous
			// reap. Finish this container's cleanup before starting Codex;
			// other live panes keep their writers and are never signaled.
			reapCtx, cancel := context.WithTimeout(context.Background(), sandbox.GraceFromEnv()+sandbox.CloseKillMargin)
			err := reapOrphans(reapCtx, []string{e.Runtime}, ctx.Scope.ContainerName, io.Discard, e.Stderr)
			cancel()
			if err != nil {
				_, _ = fmt.Fprintf(e.Stderr, "Warning: could not clean up closed Codex sessions: %v\n", err)
			}
		}
		execEnvArgs = append(execEnvArgs, e.tagLaunchPane(ctx.Scope.ContainerName)...)
		return e.runAgent(ctx.Scope.ContainerName, ctx.Agent, agentCmdArgs, execEnvArgs, opts)
	}

	// Remove a stopped container of the same name if one exists. Deliberately
	// sequenced AFTER planArgvs (which includes buildRunArgv's credential
	// validation) succeeds, not unconditionally before it as pre-#620 code
	// did: planArgvs must stay pure/read-only-safe so DryRun can reuse it,
	// which pushed rm out of it and after its call. A side effect: a launch
	// that now fails credential validation against a stopped, same-named
	// container leaves that container in place instead of deleting it — a
	// deliberate, no-worse-than-before behavior change, not an oversight.
	_ = exec.Command(e.Runtime, "rm", ctx.Scope.ContainerName).Run()

	// The last --add-dir check, as close to the create as it can be: the set
	// resolved again must equal the validated one, and no other running sandbox
	// may hold a writable mount above a target (#1460). It is deliberately
	// sequenced AFTER the rm above, which is the last runtime call between
	// validation and the create (the rm-swap tests in open_test.go pin the order),
	// so a path swapped while it ran is still caught. A refusal here has already
	// let the rm run, which only ever removes a stopped container.
	if len(ctx.AddDirs) > 0 {
		if err := e.recheckAddDirsBeforeCreate(ctx, opts); err != nil {
			return err
		}
	}
	if len(ctx.Profile.Mounts) > 0 {
		again, err := resolveHostProfile(ctx.Agent, ctx.Scope, ctx.Home)
		if err != nil {
			return err
		}
		if again.ContentIdentity != ctx.Profile.ContentIdentity {
			return fmt.Errorf("host content changed before container creation; relaunch to use the current selection")
		}
		if err := e.checkProfileWriters(again); err != nil {
			return err
		}
	}

	// Start the shared container detached, then exec this agent into it: PID 1
	// stays independent from every tmux pane, so closing the first pane can't
	// SIGHUP the container and tear down later exec sessions.
	create := exec.Command(e.Runtime, createArgv...)
	create.Stdout = nil // cenci-sand discards the container id (>/dev/null)
	// Stderr still streams to e.Stderr verbatim; the capture only retains a
	// bounded copy so createFailureError can tell a limit rejection (#1216)
	// or a dind runtime rejection (#1077) apart from an ordinary create
	// failure.
	createErr := newCapturedStderr(e.Stderr)
	create.Stderr = createErr
	if err := create.Run(); err != nil {
		return e.createFailureError(ctx.DindOn, ctx.Limits.sendsFlags(), createErr.String(), err)
	}

	// The entrypoint performs credential and plugin setup before running the
	// readiness command. Do not race the first agent against that
	// initialization.
	if err := e.waitUntilReady(ctx.Scope); err != nil {
		return err
	}
	e.warnDockerdStartupFailure(ctx)
	if err := e.activateHostProfile(ctx); err != nil {
		return err
	}
	execEnvArgs = append(execEnvArgs, e.tagLaunchPane(ctx.Scope.ContainerName)...)
	return e.runAgent(ctx.Scope.ContainerName, ctx.Agent, agentCmdArgs, execEnvArgs, opts)
}

// buildAgentCmdArgs builds the per-agent CLI flags Launch/DryRun append after
// the resolved agent binary (after a leading `exec` passthrough token for
// Codex, see buildAgentExecArgv). The container is the security boundary: the
// agent runs with full permissions inside it (rejected if root — we run as
// uid 1000 'dev'). Codex also bypasses hook trust: trust lives in the user
// config layer and provisioning never seeds it, so without the flag the
// cenci-watch hooks are silently skipped as "pending review" and sandbox
// sessions never report to the daemon. There is no supported way to persist
// trust non-interactively (openai/codex#21615), and the config trust-store
// key format is flagged in-source as temporary — the per-invocation flag is
// the only stable route (#426). Pure aside from its inputs — no printing, no
// side effects. Launch and planArgvs (and so DryRun) do not call it directly:
// they go through agentCmdArgsFor, which adds the --add-dir tokens, so the two
// can never drift.
func buildAgentCmdArgs(agent, model string) []string {
	var args []string
	switch agent {
	case "codex":
		args = []string{"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust"}
	case "opencode":
		// No --dangerously-skip-permissions equivalent exists for OpenCode:
		// permissions are config-driven via the seeded opencode.json
		// permission block. --model is only forwarded when the caller
		// explicitly passed one (DefaultModel("opencode") is "").
		if model != "" {
			return []string{"--model", model}
		}
		return nil
	default:
		args = []string{"--dangerously-skip-permissions"}
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

// agentCmdArgsFor is the one place the agent's command-line flags for a launch
// are assembled: buildAgentCmdArgs' per-agent flags, then — for Claude and
// Codex, the agents with a native --add-dir — one single-token
// "--add-dir=/repos/<slug>" per resolved added directory (#737), so a
// positional passthrough prompt that follows is not read as one more
// directory. OpenCode forwards none (it is blocked by ValidateActiveAgent
// anyway). Launch and planArgvs both call it, so the real exec and the
// dry-run preview carry identical flags; --shell needs no special case because
// buildAgentExecArgv drops these args when it attaches /bin/bash.
func agentCmdArgsFor(ctx launchCtx) []string {
	args := buildAgentCmdArgs(ctx.Agent, ctx.Model)
	if ctx.Agent == "claude" || ctx.Agent == "codex" {
		args = append(args, addDirAgentTokens(ctx.AddDirs)...)
	}
	return args
}

// appendSecretEnvPassthrough appends a bare "-e NAME" token (no "=value") to
// args when the named host env var is set and non-empty, and returns args
// unchanged otherwise. Both docker and podman resolve a value-less "-e NAME"
// client-side by looking up NAME in their own inherited environment (the
// docker/podman CLI's process environ, not the container's) — the value
// itself never becomes part of the assembled argv. Since runAgent hands off
// via syscall.Exec (execAttach), the exec'd runtime CLI's argv stays visible
// for the entire session via `ps`; emitting only the bare name keeps a
// provider secret's value out of that persistently visible argv (#759).
func appendSecretEnvPassthrough(args []string, name string) []string {
	if v := os.Getenv(name); v != "" {
		args = append(args, "-e", name)
	}
	return args
}

// hostTmuxSocket returns the absolute path of the host tmux server the
// current process's pane belongs to — the first comma-separated field of
// $TMUX (tmux's own documented format is
// "<socket-path>,<pid>,<session-id>") — or "" when $TMUX is unset (not
// running inside tmux at all). Consumed as `tmux -S <path>` by `cenci
// sandbox reap-orphans` (#1007): a path round-trips exactly, whereas
// deriving a socket name back from a path would be lossy.
func hostTmuxSocket() string {
	tmux := os.Getenv("TMUX")
	if tmux == "" {
		return ""
	}
	socket, _, _ := strings.Cut(tmux, ",")
	return socket
}

// attendedEnvName is the container-side variable carrying the resolved
// planning.attended posture (#1087), always emitted with one of exactly two
// values: "1" (a human is at this machine's keyboard and expects to be asked)
// or "0" (nobody is). Absent is deliberately NOT one of them here — it is a
// meaningful third state for the consuming skill ("no launcher resolved this;
// query the host config yourself"), reachable only on a host run that never
// went through this launcher.
const attendedEnvName = "CENCI_ATTENDED"

// attendedOn/attendedOff are the only two values ever forwarded, so the
// consumer never has to parse a third.
const (
	attendedOn  = "1"
	attendedOff = "0"
)

// attendedOriginEnvName and attendedOriginHostConfig mirror
// pipeline.AttendedOriginEnv and pipeline.AttendedOriginHostConfig (#1464);
// keep them in sync — TestAttendedOrigin_ConstantsMirrorPipeline pins the
// equality. The marker records how the forwarded CENCI_ATTENDED was resolved:
// "host-config" (read from the fleet config), "pinned" (set in the launcher's
// own environment, the dispatcher's Unattended pin) or "config-unreadable"
// (the fleet config could not be read, so the "0" is a fallback, not the
// host's answer). Only host-config exempts "0" from the pipeline's unattended
// gate, so the other two must never equal it. It is launcher-owned: the CENCI_
// reserved prefix in forwardenv.go keeps a user sandboxEnv.forward entry from
// forwarding or overriding it.
const (
	attendedOriginEnvName          = "CENCI_ATTENDED_ORIGIN"
	attendedOriginHostConfig       = "host-config"
	attendedOriginPinned           = "pinned"
	attendedOriginConfigUnreadable = "config-unreadable"
)

// resolveAttendedFlag resolves the value CENCI_ATTENDED is forwarded with.
//
// The host's ~/.config/cenci/config.json cannot simply be mounted in: the
// sandbox gives each repo its own named /home/dev volume, so the container's
// copy of that path is a container-local file no host process ever writes,
// and a file-level bind would pin the pre-toggle inode forever (the fleet
// config is written temp-file-then-rename, dispatch.writeRawConfig), while a
// directory bind would expose the whole fleet config — repos list included —
// to every sandbox. So the flag is resolved on the host, at exec time, and
// forwarded as a value.
//
// A non-empty CENCI_ATTENDED in this process's own environment wins over the
// host config: that is how a `cenci dispatch` spawn pins the flag off for a
// session nobody is watching (run.Opts.Unattended). Any non-empty value other
// than the exact "1" folds to "0" — the restrictive direction, and the same
// closed-set discipline the two forwarded values themselves keep. An EMPTY
// value is not a pin: it reads as unset and falls through to the host config,
// matching the "set and non-empty" gate the provider-key forwards in this
// same file already use, so a caller scrubbing its child environment with a
// bare `CENCI_ATTENDED=` never accidentally asserts a posture.
//
// A missing fleet config, or one without planning.attended, is the host
// saying "off" and resolves to "0". A malformed or unreadable one also
// resolves to "0" rather than failing: a broken fleet config must never make
// the sandbox unusable, and "0" is exactly today's behavior for every session
// that predates this flag.
//
// The second result is the origin forwarded as CENCI_ATTENDED_ORIGIN (#1464):
// attendedOriginPinned when the value came from the launcher's own
// environment, attendedOriginHostConfig when the fleet config was read and
// gave the answer, and attendedOriginConfigUnreadable when it could not be
// read. The pipeline's unattended gate treats "0" as a dispatcher pin unless
// the origin is host-config, so a human `cenci open` with planning.attended
// off is not mistaken for a dispatched session, while neither a pin nor an
// unreadable config's fallback "0" can ever be reported as host-config
// (default-deny: a read error is not the config saying "off"). An ambient
// CENCI_ATTENDED_ORIGIN is never consulted.
//
// The third result is the read error behind attendedOriginConfigUnreadable
// (nil otherwise), for the one-line launch warning
// (warnAttendedConfigUnreadable); the forwarded origin already carries it, so
// assembleExecEnv does not need it.
func resolveAttendedFlag() (value, origin string, err error) {
	if pinned := os.Getenv(attendedEnvName); pinned != "" {
		if pinned == attendedOn {
			return attendedOn, attendedOriginPinned, nil
		}
		return attendedOff, attendedOriginPinned, nil
	}
	attended, err := dispatch.QueryPlanningAttended("")
	if err != nil {
		return attendedOff, attendedOriginConfigUnreadable, err
	}
	if !attended {
		return attendedOff, attendedOriginHostConfig, nil
	}
	return attendedOn, attendedOriginHostConfig, nil
}

// assembleExecEnv builds the per-exec (not create-time) "-e"/"-u" argument
// list every agent exec session receives: the attach user, pane identity
// (TMUX_PANE and, alongside it, the owning tmux socket CENCI_TMUX_SOCKET —
// #1007, consumed by the reaper's (socket, pane) fallback matching, and the
// socket the launch ID is looked up on), the
// CENCI_SANDBOX marker/agent name, the resolved CENCI_ATTENDED planning
// posture (#1087 — see resolveAttendedFlag; forwarded at exec time, not
// container-create time, so a mid-session host toggle takes effect on the
// next `cenci open` instead of needing the container recreated), the
// pane-mode stop-question marker beside it when the launcher's own environment
// carries exactly CENCI_STOP_QUESTIONS=pane and that posture resolved to "0"
// (#1630, see stopQuestionsForward; per exec only, never at container
// creation), and the secret API key passthroughs forwarded per-exec only
// (never baked into the container-lifetime create-time env/PID-1 environ) as
// bare "-e NAME" tokens (see
// appendSecretEnvPassthrough; #759). Which names those are, and which agent
// each is scoped to, comes from the resolved secrets set (secretenv.go), in
// its registration order: CONTEXT7_API_KEY for every agent (it is forwarded
// here only, never at container creation, #1201), ANTHROPIC_API_KEY for
// OpenCode, OPENAI_API_KEY for Codex and OpenCode (#490), then the user's
// sandboxEnv.forward names for every agent (#1016; a configured duplicate of a
// built-in keeps the built-in's position, widened to every agent).
// Side-effect free, but it reads host state — env vars, plus the fleet config behind
// resolveAttendedFlag (#1087) — so its result depends on the host, not on
// agent alone. That is exactly why both Launch and Audit's posture
// classification (audit.go) call it rather than re-deriving this list
// independently: whatever the host says right now, they stay byte-identical
// to each other.
func assembleExecEnv(agent string, secrets secretEnvSet) []string {
	// The read error is reported once per launch by
	// warnAttendedConfigUnreadable; the origin marker already records it here.
	attended, attendedOrigin, _ := resolveAttendedFlag()
	execEnvArgs := []string{"-u", "dev",
		"-e", "TMUX_PANE=" + os.Getenv("TMUX_PANE"),
		"-e", "CENCI_TMUX_SOCKET=" + hostTmuxSocket(),
		"-e", "CENCI_SANDBOX=1",
		"-e", "CENCI_SANDBOX_AGENT=" + agent,
		"-e", attendedEnvName + "=" + attended,
		"-e", attendedOriginEnvName + "=" + attendedOrigin}
	if stopQuestionsForward(attended) {
		execEnvArgs = append(execEnvArgs, "-e", run.StopQuestionsEnv+"="+run.StopQuestionsPaneValue)
	}
	for _, name := range secrets.forwardNames(agent) {
		execEnvArgs = appendSecretEnvPassthrough(execEnvArgs, name)
	}
	return execEnvArgs
}

// stopQuestionsForward reports whether assembleExecEnv forwards the pane-mode
// stop-question marker (#1630): only when the launcher's own environment holds
// exactly run.StopQuestionsPaneValue and the resolved attended value is "0".
// Any other value, the empty string included, forwards nothing, so the
// container only ever sees the one documented value, and a session whose
// resolved posture is attended ("1") can never carry it: pane mode is never a
// human.
func stopQuestionsForward(attended string) bool {
	return attended == attendedOff && os.Getenv(run.StopQuestionsEnv) == run.StopQuestionsPaneValue
}

// resolveCenciWiring resolves the cenci binary to bind-mount and the host
// socket directory, starting the daemon on demand. The bash launcher shelled
// out to `cenci socket-dir` and `nohup cenci daemon`; natively this IS the
// cenci binary, so the socket dir comes from ipc.DefaultSocketDir() in
// process and a missing daemon is started via daemon.EnsureRunning().
// Missing wiring is never fatal — the session just won't report to the host
// status bars (a warning says so).
func (e *Engine) resolveCenciWiring() (cenciBin, socketDir string, available bool) {
	cenciBin, err := resolveHostBinary("cenci")
	if err != nil {
		// Not on PATH (dev build): mount the running executable itself.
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
		_, _ = fmt.Fprintf(e.Stderr, "Warning: cenci socket directory unavailable (%v); skipping cenci wiring for this launch.\n", dirErr)
		return cenciBin, "", false
	}

	eventsSocket := ipc.DefaultEventSocketPath()

	// The host daemon starts lazily, so right after boot the events socket may
	// not exist even though cenci is installed. Missing it here would create
	// the shared container without any cenci wiring — permanently, since the
	// container is long-lived and later launches only exec into it (#195).
	// Start the daemon ourselves (a redundant start is a no-op) and wait
	// briefly for the socket to appear.
	if !isSocket(eventsSocket) {
		daemon.EnsureRunning()
		for i := 0; i < 30 && !isSocket(eventsSocket); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}

	if isSocket(eventsSocket) {
		return cenciBin, socketDir, true
	}
	_, _ = fmt.Fprintln(e.Stderr, "Warning: cenci is installed but its events socket is unavailable; sessions in this container will not report to the host status bars.")
	return cenciBin, socketDir, false
}

// isSocket reports whether path exists and is a unix socket.
func isSocket(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

// assembleRunArgs builds the `docker/podman run` argument list, preserving
// the entrypoint contract: --user root at create time (entrypoint.sh remaps
// 'dev' to HOST_UID/HOST_GID before any process runs under it, then
// unconditionally drops privileges — #154), the detached lifecycle label,
// and the HOST_UID/HOST_GID/WORKSPACE_SCOPE env contract. Docker/Podman
// persist --user as the container's Config.User for its whole lifetime, so
// every later exec call site passes an explicit `-u dev`.
//
// The full arg list is assembled by delegating to focused sub-methods below
// (base flags, volume mounts, env vars, codex credential validation, and
// opt-in features), called in sequence and threaded through a single args
// slice, followed by the caller-resolved limitArgs (--memory/--memory-swap/
// --pids-limit, appended after the opt-in features and before the dind
// --runtime flag). The caller-resolved addDirs (#737) become read-write
// /repos/<slug> binds inside assembleVolumeMounts. Grouping by theme means
// some -v/-e flags end up in a different relative order than cenci-sand's
// original single-block layout; that's
// behaviorally identical since docker/podman treat flag order between
// distinct -v/-e flags as independent — only the trailing image + command
// (appended by the caller, buildRunArgv, after this returns) must stay last.
func (e *Engine) assembleRunArgs(agent, cenciBin, socketDir string, cenciAvailable bool, scope Scope, opts Options, home string, dindOn, azureOn bool, plugins []string, addDirs []addDirMount, limitArgs []string) ([]string, error) {
	args := e.baseRunArgs(scope, dindOn)
	args = append(args, e.assembleVolumeMounts(agent, cenciBin, socketDir, cenciAvailable, scope, home, dindOn, azureOn, addDirs)...)
	args = append(args, e.assembleEnv(agent, scope, opts, dindOn, plugins)...)

	credArgs, err := e.validateCredentials(agent, home)
	if err != nil {
		return nil, err
	}
	args = append(args, credArgs...)

	args = append(args, e.assembleOptionalFeatures(opts)...)

	// The resource-limit flags (--memory/--memory-swap/--pids-limit, #1216)
	// arrive pre-resolved from planArgvs, which owns the one runtime query
	// they may need; this function stays pure. They apply in dind mode too.
	args = append(args, limitArgs...)

	// The sysbox-runc OCI runtime replaces the default runc for this
	// container only, in dind mode. Appended last (still before the trailing
	// image + command buildRunArgv appends after this returns) so it never
	// shifts --name off the front of the argv the run-line assertions key
	// off of.
	if dindOn {
		args = append(args, "--runtime=sysbox-runc")
	}

	return args, nil
}

// buildRunArgv wraps assembleRunArgs with the trailing image + detached PID-1
// command, returning the full argv after the runtime binary (leading "run"
// token included) — exactly what Launch execs to create the detached
// container. Shared by Launch and DryRun so the create argv can never drift
// between a real launch and its dry-run preview. The validateCredentials hard
// error (inside assembleRunArgs) propagates through unchanged.
func (e *Engine) buildRunArgv(agent, cenciBin, socketDir string, cenciAvailable bool, scope Scope, opts Options, home string, dindOn, azureOn bool, plugins []string, addDirs []addDirMount, limitArgs []string) ([]string, error) {
	runArgs, err := e.assembleRunArgs(agent, cenciBin, socketDir, cenciAvailable, scope, opts, home, dindOn, azureOn, plugins, addDirs, limitArgs)
	if err != nil {
		return nil, err
	}
	runArgs = append(runArgs, scope.Image, "-c", pid1KeepaliveCommand(dindOn))
	return append([]string{"run"}, runArgs...), nil
}

// pid1KeepaliveCommand builds the trailing PID-1 keepalive command. Non-dind
// keeps the original `exec sleep infinity` verbatim — `exec` replaces bash
// entirely, cheaper when there's no shutdown signal to trap. Dind mode
// instead needs to distinguish an intentional container stop from a dockerd
// crash/OOM (#630): it installs a TERM/INT trap that touches the shutdown
// sentinel (hardcoded /home/dev/.cenci-dockerd-shutdown — this runs as PID 1
// inside the container, where dev's home is always /home/dev, mirroring
// dockerdFailureMarkerPath's own hardcoded path) before backgrounding `sleep
// infinity` and `wait`ing on it — the standard trap-then-wait container
// keepalive shape, which lets the trap actually fire while the shell blocks
// (an `exec sleep infinity` here would replace bash and make it unable to
// trap at all). sandbox/lib/dind.sh reads this same sentinel path
// (CENCI_DIND_HOME_ROOT-overridable there for tests) to classify a non-zero
// dockerd exit as an intentional shutdown, not a crash.
func pid1KeepaliveCommand(dindOn bool) string {
	if !dindOn {
		return "touch /tmp/cenci-ready && exec sleep infinity"
	}
	return "touch /tmp/cenci-ready && trap 'touch /home/dev/.cenci-dockerd-shutdown; exit 0' TERM INT && sleep infinity & wait"
}

// dockerdFailureMarkerPath is the persistent dockerd startup-failure marker
// sandbox/lib/dind.sh writes for a genuine (non-superseded) non-zero dockerd
// exit. Read via readHomeVolumeFile by both warnDockerdStartupFailure (before
// the first agent attach) and diagnose.go's "Nested Docker:" section.
const dockerdFailureMarkerPath = "/home/dev/.cenci-dockerd-startup-error"

// warnDindPlatformUnsupported prints the one-time, non-fatal warning for a
// dind request degraded away by the host-platform gate (#962). It is a
// warning rather than a hard error because the sandbox itself is perfectly
// usable without nested Docker: hard-failing here left macOS unable to open
// a sandbox at all for any repo with sandbox.dind set, and the sysbox
// install pointers dindPreflight offers cannot be followed on a Mac. The
// text names what was dropped, what breaks because of it, and both ways to
// silence it — mirroring warnDockerdStartupFailure's warn-and-continue
// shape (#630).
func (e *Engine) warnDindPlatformUnsupported() {
	_, _ = fmt.Fprintf(e.Stderr, "Warning: nested Docker (DinD) is not available on %s [%s]: sysbox-runc is a Linux-only runtime and cannot be registered with Docker Desktop's VM. Launching without it — Docker-dependent work in this session (Testcontainers, docker build/run) will not work. Pass --no-dind, or set \"sandbox\": {\"dind\": false} in .cenci/config.json, to silence this warning.\n", dindHostLabel(), errcode.SandboxDindPlatformUnsupported)
}

// warnDockerdStartupFailure surfaces a persistent dockerd startup-failure
// marker as a prominent, non-fatal warning right before the first agent
// attach (#630's Q1: warn, still attach — matches #586's non-blocking
// dockerd-start mandate; never hard-blocks or returns an error). Gated on
// ctx.DindOn so a non-dind launch never even attempts the marker read (that
// path never exists for a non-dind session's home volume). A read failure
// (#1163: the runtime itself could not be trusted, not "no marker") prints a
// distinct one-line warning naming the read failure, separate wording from
// the marker-present warning below — "we could not look" must never be
// silently indistinguishable from "nothing to report". A successful read is
// re-sanitized with the single-line/head-keeping sanitizer (on top of the
// chokepoint's multi-line one) before it's printed: this warning is a
// single line, and the marker is container-writable — an embedded "\n"
// could otherwise forge extra, legitimate-looking terminal output (#1163
// security review).
func (e *Engine) warnDockerdStartupFailure(ctx launchCtx) {
	if !ctx.DindOn {
		return
	}
	content, status := e.readHomeVolumeFile(ctx.Scope, dockerdFailureMarkerPath)
	switch status {
	case homeVolumeReadOK:
		_, _ = fmt.Fprintf(e.Stderr, "Warning: the nested Docker daemon (DinD) failed to start [%s]: %s\n", errcode.SandboxDindStartupFailure, sanitizeEventDeliveryMessage(content))
	case homeVolumeReadFailed:
		_, _ = fmt.Fprintln(e.Stderr, "Warning: could not read the dockerd startup marker; the read failed, so nested Docker (DinD) status for this session is unknown.")
	}
}

// baseRunArgs builds the container identity/lifecycle flags shared by every
// launch: name, hostname, the detached lifecycle label, the authoritative
// cenci-sand.dind=<on|off> posture label (ticket #628 — stamped on every
// newly created container so a future reuse decision never has to infer
// posture for containers created after this change), init/rm flags, workdir,
// and the create-time --user root (see assembleRunArgs's doc comment for why
// --user root is required at create time).
func (e *Engine) baseRunArgs(scope Scope, dindOn bool) []string {
	dindLabel := "off"
	if dindOn {
		dindLabel = "on"
	}
	return []string{
		"--name", scope.ContainerName,
		"--hostname", scope.Hostname,
		"--label", "cenci-sand.lifecycle=detached",
		"--label", "cenci-sand.dind=" + dindLabel,
		"-d", "--init", "--rm",
		"--workdir", scope.Workdir,
		"--user", "root",
	}
}

// assembleVolumeMounts builds every bind/named-volume mount: the workspace
// and home volumes, the resolved --add-dir binds (read-write, at
// /repos/<slug>, right after the workspace/home/agent-CLI mounts — #737), git
// config (read-only, if present), the optional cenci
// binary + host socket dir wiring (paired with its own XDG_RUNTIME_DIR and
// CENCI_SOCKET_DIR envs under the same cenciAvailable guard as the mount
// itself),
// claude credentials staging, GitHub CLI credentials staging, and — only
// under azureOn, the repo's `sandbox.azure` opt-in — Azure CLI auth
// staging. Agent CLIs
// live in the persistent home, so no agent binary is mounted here. Codex
// credentials are handled separately by validateCredentials, since a missing
// codex auth source is a hard launch error rather than an optional mount.
func (e *Engine) assembleVolumeMounts(agent, cenciBin, socketDir string, cenciAvailable bool, scope Scope, home string, dindOn, azureOn bool, addDirs []addDirMount) []string {
	args := []string{
		"-v", scope.WorkspaceBindHost + ":" + workspaceContainer,
		"-v", scope.VolumeName + ":/home/dev",
		"-v", AgentCLIVolumeName(agent) + ":/opt/cenci-agent:ro",
	}

	// Added directories (#737): read-write host binds outside the repo scope,
	// the one deliberate widening of the single-workspace mount. They are
	// already validated and symlink-resolved (resolveAddDirs), so the source is
	// bound exactly as audited.
	for _, d := range addDirs {
		args = append(args, "-v", d.Host+":"+d.Container)
	}

	// Dind's own isolated Docker storage (nested `docker` inside the sandbox
	// never touches the host runtime).
	if dindOn {
		args = append(args, "-v", scope.DindVolumeName+":/var/lib/docker")
	}

	// Git config (read-only, if exists).
	for _, gitconfig := range []string{
		filepath.Join(home, ".config", "git", "config"),
		filepath.Join(home, ".gitconfig"),
	} {
		if isRegularFile(gitconfig) {
			args = append(args, "-v", gitconfig+":/home/dev/.gitconfig:ro")
			break
		}
	}

	// Cenci (optional). TMUX_PANE is deliberately NOT set here: a
	// creation-time value lands in /proc/1/environ of the long-lived shared
	// container and goes stale once the creating pane closes, which made
	// reap-orphans kill PID 1 and tear down every attached session (#356).
	// CENCI_TMUX_SOCKET is pane-scoped identity exactly like TMUX_PANE
	// (#1007) and is bound by the same reasoning: a creation-time socket
	// value would go stale the same way, and reap-orphans' (socket, pane)
	// pair matching would misclassify using it. Both are injected per exec
	// session instead (execEnvArgs). CENCI_LAUNCH_ID (#1252) is the same kind
	// of pane-scoped identity and must never be create-time env either: it
	// would land in /proc/1/environ, outlive its pane and name a launch that
	// no longer exists. tagLaunchPane injects it per exec, after any tmux pane
	// options are recorded. CENCI_SANDBOX_CONTAINER and CENCI_SANDBOX_RUNTIME
	// (#1292) travel with it and follow the same rule.
	if cenciAvailable {
		args = append(args,
			"-v", cenciBin+":/usr/local/bin/cenci:ro",
			"-v", socketDir+":"+cenciSocketMountDest+":ro",
			"-e", "XDG_RUNTIME_DIR=/run/user/1000",
			"-e", "CENCI_SOCKET_DIR="+cenciSocketMountDest,
		)
	}

	// Claude credentials (read-only staging — entrypoint seeds into /home/dev
	// only when the volume has none, since rotating refresh tokens fork per
	// copy; #259).
	claudeCreds := filepath.Join(home, ".claude", ".credentials.json")
	if isRegularFile(claudeCreds) {
		args = append(args, "-v", claudeCreds+":/tmp/host-claude-creds/.credentials.json:ro")
	}

	// GitHub CLI credentials (read-only staging — entrypoint copies to
	// /home/dev).
	ghHosts := filepath.Join(home, ".config", "gh", "hosts.yml")
	if isRegularFile(ghHosts) {
		args = append(args, "-v", ghHosts+":/tmp/host-gh-config/hosts.yml:ro")
	}

	// Azure CLI auth (read-only staging — entrypoint seeds into /home/dev only
	// when the volume has none, since MSAL refresh tokens rotate exactly like
	// the OAuth chains of #259). Gated on the repo's `sandbox.azure` opt-in,
	// unlike the credentials above: these reach a cloud subscription, so they
	// are staged only where an `az` was baked in to use them. Each auth file is
	// mounted individually rather than binding the whole ~/.azure, so the
	// container never sees the telemetry, caches and logs that share it.
	if azureOn {
		for _, name := range azureCredFiles {
			src := filepath.Join(home, ".azure", name)
			if isRegularFile(src) {
				args = append(args, "-v", src+":"+azureCredsStageDir+"/"+name+":ro")
			}
		}
	}

	return args
}

// assembleEnv builds the non-credential, non-optional-feature -e flags:
// TERM (with the xterm-256color fallback), the CENCI_SANDBOX marker/agent
// name, CENCI_SANDBOX_PLUGINS (the resolved sandbox.plugins list, space-
// joined in config order — always set, including for the default list, so
// its absence in a running container is reserved as the legacy-container
// signal, #1002), the HOST_UID/HOST_GID/WORKSPACE_SCOPE entrypoint contract,
// the opt-in reseed-creds flag, and the COLORTERM passthrough. It carries no
// secret: provider and CONTEXT7_API_KEY secrets are forwarded per-exec only
// (assembleExecEnv), never baked into the container-lifetime create-time env
// (#759, #1201).
func (e *Engine) assembleEnv(agent string, scope Scope, opts Options, dindOn bool, plugins []string) []string {
	term := os.Getenv("TERM")
	if term == "" {
		term = "xterm-256color"
	}

	args := []string{
		"-e", "TERM=" + term,
		"-e", "CENCI_SANDBOX=1",
		"-e", "CENCI_SANDBOX_AGENT=" + agent,
		"-e", "CENCI_SANDBOX_PLUGINS=" + sandboxPluginsEnvValue(plugins),
		"-e", "CENCI_AGENT_CLI=" + AgentCLIPath(agent),
		"-e", fmt.Sprintf("HOST_UID=%d", os.Getuid()),
		"-e", fmt.Sprintf("HOST_GID=%d", os.Getgid()),
		"-e", "WORKSPACE_SCOPE=" + scope.WorkspaceScope,
	}

	// Force a reseed from the host (recovery after the volume's token chain
	// died, e.g. all sessions were revoked).
	if opts.ReseedCreds {
		args = append(args, "-e", "CENCI_SANDBOX_RESEED_CREDS=1")
	}

	if dindOn {
		args = append(args, "-e", "CENCI_SANDBOX_DIND=1")
	}

	if v := os.Getenv("COLORTERM"); v != "" {
		args = append(args, "-e", "COLORTERM="+v)
	}

	return args
}

// validateCredentials checks agent-specific auth requirements and returns
// the corresponding mount/env args. Codex and OpenCode both have a hard
// requirement here (ChatGPT/subscription sign-in and/or API key — fail hard
// if neither is present); claude credentials are optional staging handled in
// assembleVolumeMounts. A present OPENAI_API_KEY for codex is forwarded
// per-exec only (execEnvArgs above) and never baked into create-time env, so
// it only counts toward the auth check here.
func (e *Engine) validateCredentials(agent, home string) ([]string, error) {
	switch agent {
	case "codex":
		var args []string
		hasAuth := false
		codexAuth := filepath.Join(home, ".codex", "auth.json")
		if isRegularFile(codexAuth) {
			args = append(args, "-v", codexAuth+":/tmp/host-codex-creds/auth.json:ro")
			hasAuth = true
		}
		if os.Getenv("OPENAI_API_KEY") != "" {
			hasAuth = true
		}
		if !hasAuth {
			return nil, fmt.Errorf("--agent codex requires Codex auth. Run 'codex login' on the host (creates ~/.codex/auth.json) or export OPENAI_API_KEY.") //nolint:staticcheck // user-facing message ported verbatim from cenci-sand
		}
		return args, nil
	case "opencode":
		// Unlike codex, a present provider API key is forwarded per-exec
		// only (execEnvArgs above) and must never be baked into the
		// create-time env, so it only counts toward hasAuth here.
		var args []string
		hasAuth := false
		opencodeAuth := filepath.Join(home, ".local", "share", "opencode", "auth.json")
		if isRegularFile(opencodeAuth) {
			args = append(args, "-v", opencodeAuth+":/tmp/host-opencode-creds/auth.json:ro")
			hasAuth = true
		}
		if os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "" {
			hasAuth = true
		}
		if !hasAuth {
			return nil, fmt.Errorf("--agent opencode requires OpenCode auth. Run 'opencode auth login' on the host (creates ~/.local/share/opencode/auth.json) or export ANTHROPIC_API_KEY/OPENAI_API_KEY.") //nolint:staticcheck // mirrors the codex auth error's punctuation
		}
		return args, nil
	default:
		return nil, nil
	}
}

// assembleOptionalFeatures builds the flags for opt-in isolation-weakening
// features: --network host (with a warning, since the container is the
// security boundary).
func (e *Engine) assembleOptionalFeatures(opts Options) []string {
	var args []string

	// Host network mode (fallback for manual OAuth inside container).
	if opts.HostNetwork {
		_, _ = fmt.Fprintln(e.Stderr, "Warning: --host-network weakens the container's isolation boundary (the container is the security boundary); only use it for manual OAuth callback.")
		args = append(args, "--network", "host")
	}

	return args
}

// isRegularFile reports whether path exists and is a regular file.
func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// lifecycleLabel reads the container's cenci-sand.lifecycle label; containers
// created by this launcher initialize asynchronously and carry "detached",
// older attached containers have no label and are already initialized.
func (e *Engine) lifecycleLabel(name string) (string, error) {
	out, err := e.inspectFormat(name,
		`{{ index .Config.Labels "cenci-sand.lifecycle" }}`, "lifecycle label")
	if err != nil {
		return "", err
	}
	return trimTrailingNewline(string(out)), nil
}

func (e *Engine) containerHasSharedAgentMount(name, agent string) (bool, error) {
	out, err := e.inspectFormat(name,
		`{{range .Mounts}}{{printf "%s|%s|%t\n" .Name .Destination .RW}}{{end}}`, "mounts")
	if err != nil {
		return false, err
	}
	want := AgentCLIVolumeName(agent) + "|/opt/cenci-agent|false"
	for _, line := range splitLines(string(out)) {
		if line == want {
			return true, nil
		}
	}
	return false, nil
}

// reuseMount is a single mount's source/destination pair, as read back by
// inspectReusePosture — used both for the host-socket matcher
// (mountExposesHostSocket) and the legacy /var/lib/docker storage-mount DinD
// signal (deriveDindPosture).
type reuseMount struct {
	Source      string
	Destination string
}

// reusePosture is the read-only container-reuse probe result inspectReusePosture
// returns: the cenci-sand.dind label (authoritative for containers created
// after ticket #628), the configured OCI runtime, whether
// CENCI_SANDBOX_DIND=1 is present in the container's create-time env, and
// every mount's source/destination pair.
type reusePosture struct {
	DindLabel string
	Runtime   string
	DindEnv   bool
	Mounts    []reuseMount
}

// reuseDindPosture is the tri-state derived DinD posture for an existing
// container (ticket #628). Named reuseDindPosture rather than dindPosture to
// avoid colliding with the existing dindPosture function in audit.go.
type reuseDindPosture int

const (
	dindOff reuseDindPosture = iota
	dindOn
	dindUnknown
)

// inspectReusePosture reads back everything planArgvs needs to decide
// whether a running same-name container is safe to reuse: the cenci-sand.dind
// label, HostConfig.Runtime, whether CENCI_SANDBOX_DIND=1 is set, and every
// mount's source/destination. One combined inspect call keeps the fake-runtime
// surface (and the #493 keep-in-sync burden) minimal.
func (e *Engine) inspectReusePosture(name string) (reusePosture, error) {
	out, err := e.inspectFormat(name,
		`{{index .Config.Labels "cenci-sand.dind"}}|{{.HostConfig.Runtime}}|{{range .Config.Env}}{{if eq . "CENCI_SANDBOX_DIND=1"}}1{{end}}{{end}}
{{range .Mounts}}{{.Source}}::{{.Destination}}
{{end}}`, "reuse posture")
	if err != nil {
		return reusePosture{}, err
	}
	p, err := parseReusePosture(string(out))
	if err != nil {
		return reusePosture{}, fmt.Errorf("%s inspect %s reuse posture: %w", e.Runtime, name, err)
	}
	return p, nil
}

// parseReusePosture parses inspectReusePosture's stdout: line 1 is
// "<label>|<runtime>|<dindenv 0-or-1>"; remaining lines are
// "<source>::<destination>" per mount.
//
// It fails closed (watch/docs/go-gotchas.md #598) rather than silently
// defaulting to the zero-value reusePosture{} on unrecognized shape: an
// empty/truncated/garbled inspect response would produce that same zero
// value, which deriveDindPosture and mountExposesHostSocket both read as
// the fully permissive outcome (no host socket, dindOff) —
// indistinguishable from a legitimately compatible legacy container. A
// line that fails to split on "::" is rejected the same way rather than
// silently dropped, since the dropped line could be exactly the
// host-socket bind or DinD storage mount the security checks depend on
// (ticket #628).
//
// Real `docker inspect --format` appends its own trailing newline on top of
// the template's own per-mount "\n", so the captured stdout always ends with
// one blank line after the last mount (or right after the header when there
// are no mounts). That blank line is an artifact of the inspect output's
// fixed structure, not attacker/container-supplied mount data, so trailing
// empty mount lines are trimmed before parsing rather than rejected — any
// non-trailing empty or malformed line still fails closed as before
// (ticket #684).
func parseReusePosture(out string) (reusePosture, error) {
	lines := splitLines(out)
	if len(lines) == 0 {
		return reusePosture{}, fmt.Errorf("empty reuse posture output")
	}
	fields := strings.SplitN(lines[0], "|", 3)
	if len(fields) != 3 {
		return reusePosture{}, fmt.Errorf("malformed reuse posture header %q: expected 3 %q-delimited fields, got %d", lines[0], "|", len(fields))
	}
	p := reusePosture{
		DindLabel: fields[0],
		Runtime:   fields[1],
		DindEnv:   fields[2] == "1",
	}
	mountLines := lines[1:]
	for len(mountLines) > 0 && mountLines[len(mountLines)-1] == "" {
		mountLines = mountLines[:len(mountLines)-1]
	}
	for _, line := range mountLines {
		// Exactly one delimiter: a second "::" would be split at the first one
		// and could hide a /repos destination inside the "destination" half
		// (#737); path validation already refuses ':' in an added directory.
		// A ":::" run is one "::" by count but still ambiguous (source "/x:"
		// with destination "/repos/y", or source "/x" with destination
		// ":/repos/y", which Cut would pick and hide from the /repos set).
		if strings.Count(line, "::") != 1 || strings.Contains(line, ":::") {
			return reusePosture{}, fmt.Errorf("malformed reuse posture mount line %q: expected \"source::destination\"", line)
		}
		source, dest, _ := strings.Cut(line, "::")
		p.Mounts = append(p.Mounts, reuseMount{Source: source, Destination: dest})
	}
	return p, nil
}

// deriveDindPosture derives the tri-state DinD posture for an existing
// container (ticket #628's Derivation rules):
//
//   - Label "on"/"off" is authoritative for containers created after this
//     change, even if it conflicts with the legacy signals below.
//   - Empty label (legacy container, created before this change): derive
//     from HostConfig.Runtime == "sysbox-runc" OR CENCI_SANDBOX_DIND=1 OR a
//     /var/lib/docker mount — any single signal means dindOn, else dindOff.
//   - Any other label value is ambiguous metadata and must be rejected
//     conservatively (watch/docs/go-gotchas.md #598: never collapse an
//     unrecognized enum value into the safest-looking case) rather than
//     treated as either dindOn or dindOff.
func deriveDindPosture(p reusePosture) reuseDindPosture {
	switch p.DindLabel {
	case "on":
		return dindOn
	case "off":
		return dindOff
	case "":
		if p.Runtime == "sysbox-runc" || p.DindEnv {
			return dindOn
		}
		for _, m := range p.Mounts {
			if m.Destination == "/var/lib/docker" {
				return dindOn
			}
		}
		return dindOff
	default:
		return dindUnknown
	}
}

// mountExposesHostSocket reports whether any mount's source or destination
// basename is docker.sock/podman.sock — the retired --docker DooD leftover
// this ticket rejects, even when the shared agent-CLI mount is otherwise
// compatible. It must not match the cenci socket-dir mount (a directory) or
// ordinary workspace/home mounts (plan Risks: over-broad socket match).
func mountExposesHostSocket(mounts []reuseMount) bool {
	for _, m := range mounts {
		if isHostSocketBasename(m.Source) || isHostSocketBasename(m.Destination) {
			return true
		}
	}
	return false
}

// isHostSocketBasename reports whether path's basename is a host Docker/Podman
// socket filename.
func isHostSocketBasename(path string) bool {
	base := filepath.Base(path)
	return base == "docker.sock" || base == "podman.sock"
}

// warnIfUnwired detects a running container that either was created while
// the host events socket was missing, or was wired to a cenci socket dir
// that has since moved — attaching can never bring the cenci wiring back or
// repoint an existing bind mount (mounts are fixed for the container's
// lifetime), so say how to fix it instead of letting sessions silently
// vanish from the host status bars (#195) or silently keep writing to a
// stale, no-longer-watched host directory (#1143).
//
// The inspect template widens from destination-only to "source::destination"
// per mount so the cenci socket mount's SOURCE (not just its destination) can
// be compared against socketDir, the host socket dir currently resolved by
// resolveCenciWiring. Three outcomes:
//   - no mount's destination matches cenciSocketMountDest: unwired container,
//     the existing #195 warning.
//   - a matching-destination mount's source (after filepath.Clean on both
//     sides) differs from filepath.Clean(socketDir): the container is wired
//     to a stale socket dir, a NEW warning distinct from the #195 wording.
//   - a matching-destination mount's source matches: no warning.
//
// A mount line that fails to split on "::" is treated the same as no
// matching mount at all (the conservative #195 warning) rather than silently
// skipped, since the unparseable line could be hiding exactly the cenci
// socket mount this check depends on (watch/docs/go-gotchas.md #598: never
// collapse an unrecognized shape into the permissive branch).
func (e *Engine) warnIfUnwired(name string, cenciAvailable bool, socketDir string) error {
	if !cenciAvailable {
		return nil
	}
	out, err := e.inspectFormat(name,
		`{{range .Mounts}}{{.Source}}::{{.Destination}}{{"\n"}}{{end}}`, "mounts")
	if err != nil {
		return err
	}
	wantSocketDir := filepath.Clean(socketDir)
	for _, line := range splitLines(string(out)) {
		if line == "" {
			continue
		}
		source, dest, ok := strings.Cut(line, "::")
		if !ok {
			e.warnUnwired(name)
			return nil
		}
		if dest != cenciSocketMountDest {
			continue
		}
		if filepath.Clean(source) != wantSocketDir {
			e.warnStaleSocketMount(name, source, socketDir)
		}
		return nil
	}
	e.warnUnwired(name)
	return nil
}

// warnUnwired prints the #195 "no cenci wiring at all" warning.
func (e *Engine) warnUnwired(name string) {
	_, _ = fmt.Fprintf(e.Stderr, "Warning: container '%s' was created without cenci wiring; its sessions will not report to the host status bars. Run '%s stop %s' and relaunch to fix.\n", name, e.Runtime, name)
}

// warnStaleSocketMount prints the #1143 "wired to a since-moved socket dir"
// warning, distinct from warnUnwired's wording.
func (e *Engine) warnStaleSocketMount(name, source, socketDir string) {
	_, _ = fmt.Fprintf(e.Stderr, "Warning: container '%s' has a stale cenci socket mount (source %s), but the host socket dir is now %s; its sessions will not report to the host status bars. Run '%s stop %s' and relaunch to fix.\n", name, source, socketDir, e.Runtime, name)
}

// maybePrintSandboxPluginsNote prints one informational line to e.Stdout,
// before Launch's create/attach decision, naming what pipeline plugins this
// sandbox will provision — but only when the resolved plugins list differs
// (set-wise) from DefaultSandboxPlugins(); the common default-pair case
// prints nothing (#1002 AC). The empty-list case gets distinct wording from
// a narrowed-but-non-empty subset.
func (e *Engine) maybePrintSandboxPluginsNote(plugins []string) {
	if !sandboxPluginsDiffer(plugins, sandboxPluginsEnvValue(DefaultSandboxPlugins()), true) {
		return
	}
	if len(plugins) == 0 {
		_, _ = fmt.Fprintln(e.Stdout, "Note: sandbox.plugins in .cenci/config.json is an empty list — no pipeline plugins will be provisioned in this sandbox.")
		return
	}
	_, _ = fmt.Fprintf(e.Stdout, "Note: sandbox.plugins in .cenci/config.json narrows this sandbox's provisioned pipeline plugins to: %s.\n", strings.Join(plugins, ", "))
}

// inspectContainerSandboxPluginsTimeout bounds inspectContainerSandboxPlugins'
// inspect call so a wedged docker/podman daemon can't hang the attach path —
// this probe is documented (warnSandboxPluginsDrift) to never block the
// attach, and a timeout expiring must resolve like any other probe failure
// (ok=false), never as a blocking error (#1002 security review).
const inspectContainerSandboxPluginsTimeout = 3 * time.Second

// inspectContainerSandboxPlugins is a best-effort, non-blocking probe of a
// running container's actual create-time CENCI_SANDBOX_PLUGINS env value,
// used only for the attach-path drift warning (warnSandboxPluginsDrift). It
// deliberately does NOT reuse or extend inspectReusePosture/
// parseReusePosture, which fail closed by design (#628/#684) — this probe
// must never block the attach, so every error or parse failure (including a
// timeout) swallows into ok=false rather than propagating (#1002). found
// reports whether the running container carries a CENCI_SANDBOX_PLUGINS
// entry at all (absent means a legacy container predating this ticket); it
// is only meaningful when ok is true.
//
// The --format template filters server-side (only the CENCI_SANDBOX_PLUGINS
// entry ever leaves the container runtime and crosses into this process),
// rather than dumping the container's whole env and filtering in Go — the
// full env can carry secrets (a container created before #1201 still holds
// CONTEXT7_API_KEY in its create-time env, and any future create-time secret
// would too) that have no business transiting the launcher (#1002 security
// review).
func (e *Engine) inspectContainerSandboxPlugins(name string) (value string, found, ok bool) {
	out, err := runtimeOutput(inspectContainerSandboxPluginsTimeout, e.Runtime, "inspect", "--format",
		`{{range .Config.Env}}{{if eq (index (split . "=") 0) "CENCI_SANDBOX_PLUGINS"}}{{.}}{{end}}{{end}}`, name)
	if err != nil {
		return "", false, false
	}
	for _, line := range splitLines(string(out)) {
		if rest, cut := strings.CutPrefix(line, "CENCI_SANDBOX_PLUGINS="); cut {
			return rest, true, true
		}
	}
	return "", false, true
}

// warnSandboxPluginsDrift prints a best-effort attach-path warning when
// ctx's resolved plugin list drifts (set-wise) from an already-running
// container's actual CENCI_SANDBOX_PLUGINS — never auto-recreating, and
// never blocking the attach when the probe fails (inspectContainerSandbox
// Plugins swallows every failure into ok=false). The container's read-back
// value is rendered with %q (Q&A #7): the launcher validates what it writes
// against the closed set, but a container created by any other means could
// carry arbitrary bytes there.
func (e *Engine) warnSandboxPluginsDrift(ctx launchCtx) {
	value, found, ok := e.inspectContainerSandboxPlugins(ctx.Scope.ContainerName)
	if !ok {
		return
	}
	if !sandboxPluginsDiffer(ctx.Plugins, value, found) {
		return
	}
	_, _ = fmt.Fprintf(e.Stderr, "Warning: running container '%s' has a different sandbox plugin list than the resolved config (container has %q); run 'cenci sandbox stop %s' and relaunch to apply the new list.\n", ctx.Scope.ContainerName, value, ctx.Scope.ContainerName)
}

func (e *Engine) containerStartupState(name string) (status, exitCode string, err error) {
	out, err := e.inspectFormat(name, "{{.State.Status}} {{.State.ExitCode}}", "state")
	if err != nil {
		return "", "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", "", fmt.Errorf("unexpected container state %q", strings.TrimSpace(string(out)))
	}
	return fields[0], fields[1], nil
}

// homeVolumeReadStatus classifies a readHomeVolumeFile outcome into three
// distinct classes (#1163) so callers can tell "the marker legitimately does
// not exist" apart from "we could not even look" — collapsing them into a
// single ok bool made a docker/podman daemon failure (`run --entrypoint
// /bin/cat` exiting 125) indistinguishable from a legitimately missing
// marker (`cat`'s ordinary exit 1), which made several Diagnose findings
// falsely report "no failure recorded" when the truth was "we could not
// look" (watch/docs/go-gotchas.md #598/#822: never collapse a legitimate
// false answer and a command failure into the same value).
type homeVolumeReadStatus int

const (
	// homeVolumeReadOK means the read succeeded and the raw content was
	// non-empty before sanitization. The sanitized content this status
	// pairs with can still be "" in the rare case the raw bytes consisted
	// entirely of control/bidi runes the sanitizer strips — callers that
	// render it must handle that case explicitly rather than assuming
	// non-empty (see pluginManifestVersionDisplay).
	homeVolumeReadOK homeVolumeReadStatus = iota
	// homeVolumeReadAbsent means the marker legitimately does not exist:
	// `cat` exited non-zero for a reason other than 125/126/127 (its
	// ordinary "no such file" exit 1), or the read succeeded but returned
	// empty content.
	homeVolumeReadAbsent
	// homeVolumeReadFailed means the read itself could not be trusted: the
	// container runtime rejected or couldn't execute the request (exit
	// 125/126/127), or the runtime binary itself could not be invoked at
	// all (a non-*exec.ExitError, e.g. "executable file not found").
	homeVolumeReadFailed
)

// classifyHomeVolumeReadExit classifies a `run --entrypoint /bin/cat` exit
// code (#1163): 125 ("docker/podman run itself rejected the request"), 126
// ("command invoked cannot execute"), and 127 ("command not found") all mean
// the runtime could not even attempt the read, so they're read-failed. Any
// other non-zero exit is `cat`'s own ordinary "no such file" signal (exit 1)
// or similar, which is a legitimately absent marker.
func classifyHomeVolumeReadExit(exitCode int) homeVolumeReadStatus {
	switch exitCode {
	case 125, 126, 127:
		return homeVolumeReadFailed
	default:
		return homeVolumeReadAbsent
	}
}

// readHomeVolumeFile reads path from scope's home volume via a short-lived
// container (`run --rm --user root --entrypoint /bin/cat ...`), since the
// failed workload container may already be gone (auto-removed by --rm). It
// returns the sanitized, trimmed content and a homeVolumeReadStatus
// classifying the outcome (#1163). Successful, non-empty content is passed
// through sanitizeHomeVolumeContent (diagnose.go) before it's returned, so
// every caller downstream of this chokepoint automatically gets
// control/bidi-byte stripping and bounded, tail-keeping truncation without
// having to sanitize individually.
func (e *Engine) readHomeVolumeFile(scope Scope, path string) (string, homeVolumeReadStatus) {
	cmd := exec.Command(e.Runtime, "run", "--rm", "--user", "root", "--entrypoint", "/bin/cat",
		"-v", scope.VolumeName+":/home/dev", scope.Image, path)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			// The runtime binary itself failed to run (e.g. not found on
			// PATH) — not `cat` reporting anything, ExitError or otherwise.
			// This will make all three home-volume reads and the `docker
			// logs` fallback fail identically — worth surfacing here so the
			// operator isn't misdirected to a generic fallback message
			// later, unaware the runtime itself was unreachable (#473).
			// classifyHomeVolumeReadExit's own callers (nestedDockerFinding,
			// warnDockerdStartupFailure, etc.) surface a read-failed finding
			// or warning for the ExitError case below, so this is the only
			// stderr warning readHomeVolumeFile itself prints.
			_, _ = fmt.Fprintf(e.Stderr, "Warning: failed to run %s to read %s from the home volume (%v); startup diagnostics may be incomplete.\n", e.Runtime, path, err)
			return "", homeVolumeReadFailed
		}
		return "", classifyHomeVolumeReadExit(exitErr.ExitCode())
	}
	// The OK-vs-absent decision is made on the RAW trimmed bytes, before
	// sanitization — deciding it after sanitizing would let a genuinely
	// successful read (exit 0, non-empty raw content) that happens to
	// consist entirely of stripped control/bidi bytes sanitize down to "",
	// misclassifying it as homeVolumeReadAbsent ("legitimately does not
	// exist") when the truth is "we read real content, all of which turned
	// out to be unprintable". homeVolumeReadOK's own content can still be
	// "" after this sanitize call in that edge case — callers that render
	// it already anticipate an OK-but-empty content (e.g.
	// pluginManifestVersionDisplay's own emptiness check).
	raw := strings.TrimSpace(string(out))
	if raw == "" {
		return "", homeVolumeReadAbsent
	}
	return sanitizeHomeVolumeContent(raw), homeVolumeReadOK
}

// lastLines returns at most the last n lines of s.
func lastLines(s string, n int) string {
	lines := splitLines(s)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// startupFailureDetail returns diagnostic detail for a container that failed
// during startup, checked in precedence order:
//
//  1. /home/dev/.cenci-agent-startup-error — sandbox/entrypoint.sh writes a
//     human-readable message here and exits non-zero when the agent CLI path
//     is missing or not executable, before the readiness marker is ever
//     touched, so this persistent marker is checked first.
//  2. /home/dev/.cenci-boot.log — the entrypoint's teed boot log (last 50
//     lines), covering any other entrypoint failure that occurred after the
//     boot log tee was installed.
//  3. /home/dev/.cenci-startup-failed — the generic EXIT-trap marker the
//     entrypoint writes for any non-zero exit once the tee is installed, for
//     failures where the boot log itself is empty.
//  4. The container's last 50 `docker/podman logs` lines (sanitized with the
//     multi-line sanitizer, #1163), for failures outside the entrypoint's
//     own diagnostics (e.g. before the tee/trap were installed).
//  5. A read-failed fallback string, if ANY of the three home-volume reads
//     above (#1163's Q1) came back homeVolumeReadFailed and the logs
//     fallback yielded nothing — "we could not look" must never be silently
//     reported as the fully generic fallback below, which claims the
//     entrypoint was definitively found to have failed with no diagnostic
//     trace.
//  6. A fully generic fallback string, only when every one of the three
//     reads was definitively homeVolumeReadAbsent (never failed) and the
//     logs fallback also yielded nothing.
//
// All home-volume reads happen via a short-lived container against the home
// volume, since the failed container itself may already be gone.
//
// The returned errcode.Code classifies which case fired:
// errcode.SandboxStartAgentCLIMissing for case 1 (the agent-CLI-missing
// marker); errcode.SandboxStartGenericEntrypoint for every other case
// (2 through 6), since they all represent the same "generic entrypoint
// failure" class the ticket distinguishes from the agent-CLI-missing case.
func (e *Engine) startupFailureDetail(scope Scope) (string, errcode.Code) {
	anyReadFailed := false

	// Each tier below only treats the read as a "hit" when it's OK AND
	// non-empty: fix #2 (#1163 security review) made readHomeVolumeFile
	// return (homeVolumeReadOK, "") for a genuinely successful read whose
	// content sanitizes down to empty (e.g. a marker containing only
	// stripped control bytes), rather than misclassifying it as Absent. If
	// a plain `case homeVolumeReadOK` matched that, a container could write
	// an all-control-byte marker to suppress every remaining tier (and the
	// anyReadFailed fallback) down to a bare error code with no detail —
	// falling through on OK-but-empty, exactly like the existing
	// fall-through on Absent, closes that (#1163 security re-review).

	content, status := e.readHomeVolumeFile(scope, "/home/dev/.cenci-agent-startup-error")
	switch {
	case status == homeVolumeReadOK && content != "":
		return content, errcode.SandboxStartAgentCLIMissing
	case status == homeVolumeReadFailed:
		anyReadFailed = true
	}

	content, status = e.readHomeVolumeFile(scope, "/home/dev/.cenci-boot.log")
	switch {
	case status == homeVolumeReadOK && content != "":
		return lastLines(content, 50), errcode.SandboxStartGenericEntrypoint
	case status == homeVolumeReadFailed:
		anyReadFailed = true
	}

	content, status = e.readHomeVolumeFile(scope, "/home/dev/.cenci-startup-failed")
	switch {
	case status == homeVolumeReadOK && content != "":
		return content, errcode.SandboxStartGenericEntrypoint
	case status == homeVolumeReadFailed:
		anyReadFailed = true
	}

	logs := exec.Command(e.Runtime, "logs", "--tail", "50", scope.ContainerName)
	if out, err := logs.CombinedOutput(); err == nil {
		if sanitized := sanitizeHomeVolumeContent(strings.TrimSpace(string(out))); sanitized != "" {
			return sanitized, errcode.SandboxStartGenericEntrypoint
		}
	}

	if anyReadFailed {
		return "could not read startup diagnostics from the container runtime (the read failed)", errcode.SandboxStartGenericEntrypoint
	}
	return "entrypoint exited before initialization completed", errcode.SandboxStartGenericEntrypoint
}

// waitUntilReady polls for the entrypoint's /tmp/cenci-ready marker so the
// first agent never races credential/plugin initialization. An entrypoint
// failure is surfaced immediately from its persistent marker or container
// logs instead of degrading into a generic 60-second timeout.
func (e *Engine) waitUntilReady(scope Scope) error {
	for attempt := 0; attempt < readyPollAttempts; attempt++ {
		if exec.Command(e.Runtime, "exec", "-u", "dev", scope.ContainerName, "test", "-e", "/tmp/cenci-ready").Run() == nil {
			return nil
		}
		status, exitCode, err := e.containerStartupState(scope.ContainerName)
		if err != nil && attempt < 3 {
			time.Sleep(readyPollInterval)
			continue
		}
		if err != nil || status == "exited" || status == "dead" {
			displayStatus, displayExit := status, exitCode
			if err != nil {
				displayStatus, displayExit = "unknown", "unknown"
			}
			detail, code := e.startupFailureDetail(scope)
			return fmt.Errorf("container '%s' failed during startup (status %s, exit %s) [%s]: %s",
				scope.ContainerName, displayStatus, displayExit, code, detail)
		}
		time.Sleep(readyPollInterval)
	}
	return fmt.Errorf("container '%s' did not become ready within 60 seconds.", scope.ContainerName) //nolint:staticcheck // user-facing message ported verbatim from cenci-sand
}

// runAgent execs the runtime CLI in place of this process for the final
// interactive attach (`exec -it ...`), so the docker/podman CLI owns the
// TTY/signals/resize and its exit code propagates natively. Only returns on
// failure.
func (e *Engine) runAgent(name, agent string, agentCmdArgs, execEnvArgs []string, opts Options) error {
	runtimePath, err := exec.LookPath(e.Runtime)
	if err != nil {
		return fmt.Errorf("%s not found on PATH: %w", e.Runtime, err)
	}

	if opts.Shell {
		_, _ = fmt.Fprintf(e.Stdout, "Attaching shell to running '%s'...\n", name)
	}
	argv := append([]string{runtimePath}, buildAgentExecArgv(name, agent, agentCmdArgs, execEnvArgs, opts)...)
	return execAttach(runtimePath, argv, os.Environ())
}

// buildAgentExecArgv builds the interactive agent-attach argv (after the
// runtime binary): the per-exec env, the DISABLE_UPDATES=1 native-update
// suppression (claude, non-shell only), the container name, and either
// /bin/bash (--shell) or the resolved agent binary with its per-agent flags
// and the trailing "--" forwarded args. A Codex passthrough that starts with
// `exec` (the finite ci-repair template, #1455) gets the agent flags after that
// `exec` -- `codex exec <flags> <prompt>`, the position `codex exec` accepts --
// rather than before it. In a direct Herdr terminal an interactive launch
// also announces its initial agent status on the container PTY. runAgent and
// DryRun build the same argv for that host terminal.
func buildAgentExecArgv(name, agent string, agentCmdArgs, execEnvArgs []string, opts Options) []string {
	argv := []string{"exec", "-it"}
	argv = append(argv, execEnvArgs...)
	if !opts.Shell && agent == "claude" {
		argv = append(argv, "-e", "DISABLE_UPDATES=1")
	}
	argv = append(argv, name)
	if opts.Shell {
		return append(argv, "/bin/bash")
	}
	if herdr.InTerminal() {
		argv = appendHerdrStatusCommand(argv, agent, opts.AgentArgs)
	}
	argv = append(argv, AgentCLIPath(agent))
	passthrough := opts.AgentArgs
	if agent == "codex" && len(passthrough) > 0 && passthrough[0] == "exec" {
		argv = append(argv, "exec")
		passthrough = passthrough[1:]
	}
	argv = append(argv, agentCmdArgs...)
	return append(argv, passthrough...)
}

// trimTrailingNewline drops a single trailing newline (command output).
func trimTrailingNewline(s string) string {
	if len(s) > 0 && s[len(s)-1] == '\n' {
		return s[:len(s)-1]
	}
	return s
}

// splitLines splits command output into lines without the trailing empty
// element a final newline would produce.
func splitLines(s string) []string {
	return sandbox.SplitLines(s)
}
