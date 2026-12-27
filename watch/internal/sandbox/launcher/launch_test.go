package launcher

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux/tmuxtest"
)

// TestValidateAgent pins the launcher's single agent gate: claude, codex, and
// opencode (#490) are the only accepted values; anything else is a usage
// error.
func TestValidateAgent(t *testing.T) {
	cases := []struct {
		agent   string
		wantErr bool
	}{
		{"claude", false},
		{"codex", false},
		{"opencode", false},
		{"gemini", true},
		{"", true},
	}
	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			err := ValidateAgent(tc.agent)
			if tc.wantErr && err == nil {
				t.Errorf("ValidateAgent(%q) = nil, want a usage error", tc.agent)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("ValidateAgent(%q) = %v, want nil", tc.agent, err)
			}
		})
	}
}

// TestDefaultModel pins the per-agent model default applied when neither a
// shortcut nor an explicit --model chose one. OpenCode has no cenci-side
// model default: config-driven permissions with no --model equivalent to
// force, so DefaultModel("opencode") must return "" and --model is only
// forwarded when the user explicitly passes one (#490).
func TestDefaultModel(t *testing.T) {
	cases := []struct {
		agent string
		want  string
	}{
		{"claude", "sonnet"},
		{"codex", "gpt-6.1-terra"},
		{"opencode", ""},
	}
	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			if got := DefaultModel(tc.agent); got != tc.want {
				t.Errorf("DefaultModel(%q) = %q, want %q", tc.agent, got, tc.want)
			}
		})
	}
}

// Creation-time env must never carry TMUX_PANE: `docker run -e TMUX_PANE=...`
// lands in /proc/1/environ of the long-lived shared container and goes stale
// as soon as the creating pane closes, at which point `cenci sandbox
// reap-orphans` classified PID 1 as an orphan, killed it, and tore down the
// container with every attached agent session (#356). Pane identity is
// injected per exec session instead (Launch's execEnvArgs).
func TestAssembleRunArgs_NoCreationTimeTmuxPane(t *testing.T) {
	t.Setenv("TMUX_PANE", "%20")
	home := t.TempDir()
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
	scope := Scope{
		ContainerName:     "claude-cenci-repo",
		VolumeName:        "claude-cenci-repo-home",
		Hostname:          "cenci-repo",
		Image:             "claude-cenci-repo:latest",
		WorkspaceBindHost: t.TempDir(),
		Workdir:           "/workspace",
		WorkspaceScope:    "repo",
	}

	args, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, scope, Options{Agent: "claude"}, home, false, false, DefaultSandboxPlugins(), nil, nil)
	if err != nil {
		t.Fatalf("assembleRunArgs: %v", err)
	}

	for _, a := range args {
		if strings.Contains(a, "TMUX_PANE") {
			t.Errorf("container-creation args must not carry TMUX_PANE (goes stale on the shared container, #356); got %q in:\n%s", a, strings.Join(args, " "))
		}
	}
}

// -- ticket #1216: resource-limit flags in the assembled create argv --------

// limitsTestScope is a minimal repo scope with a dind volume, shared by the
// #1216 argv-composition tests below.
func limitsTestScope(t *testing.T) Scope {
	t.Helper()
	return Scope{
		ContainerName:     "claude-cenci-repo",
		VolumeName:        "claude-cenci-repo-home",
		DindVolumeName:    "claude-cenci-dind-repo",
		Hostname:          "cenci-repo",
		Image:             "claude-cenci-repo:latest",
		WorkspaceBindHost: t.TempDir(),
		Workdir:           "/workspace",
		WorkspaceScope:    "repo",
	}
}

// TestAssembleRunArgs_LimitArgsAreCarriedVerbatim pins that assembleRunArgs
// stays pure: the limit flags it is handed appear in the create argv
// unchanged, and handing it none (a launch with both opt-outs) adds no limit
// flag at all.
func TestAssembleRunArgs_LimitArgsAreCarriedVerbatim(t *testing.T) {
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
	scope := limitsTestScope(t)
	limitArgs := []string{"--memory", "8192m", "--memory-swap", "8192m", "--pids-limit", "4096"}

	with, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, scope, Options{Agent: "claude"}, t.TempDir(), false, false, DefaultSandboxPlugins(), nil, limitArgs)
	if err != nil {
		t.Fatalf("assembleRunArgs with limits: %v", err)
	}
	if !containsSubsequence(with, limitArgs) {
		t.Errorf("assembleRunArgs dropped or reordered the limit flags %v; got:\n%s", limitArgs, strings.Join(with, " "))
	}

	without, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, scope, Options{Agent: "claude"}, t.TempDir(), false, false, DefaultSandboxPlugins(), nil, nil)
	if err != nil {
		t.Fatalf("assembleRunArgs without limits: %v", err)
	}
	for _, flag := range []string{"--memory", "--memory-swap", "--pids-limit"} {
		if slices.Contains(without, flag) {
			t.Errorf("assembleRunArgs emitted %s although no limit flags were passed; got:\n%s", flag, strings.Join(without, " "))
		}
	}
}

// TestAssembleRunArgs_Dind_LimitFlagsAlongsideSysboxRuntime is AC8: limits
// also apply in DinD mode, so the limit flags and --runtime=sysbox-runc must
// be in the same create argv, with sysbox-runc still the last flag before the
// image + command.
func TestAssembleRunArgs_Dind_LimitFlagsAlongsideSysboxRuntime(t *testing.T) {
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
	scope := limitsTestScope(t)
	limitArgs := []string{"--memory", "8192m", "--memory-swap", "8192m", "--pids-limit", "4096"}

	args, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, scope, Options{Agent: "claude"}, t.TempDir(), true, false, DefaultSandboxPlugins(), nil, limitArgs)
	if err != nil {
		t.Fatalf("assembleRunArgs (dind): %v", err)
	}

	if !containsSubsequence(args, limitArgs) {
		t.Errorf("dind create argv is missing the limit flags %v; got:\n%s", limitArgs, strings.Join(args, " "))
	}
	runtimeIdx := slices.Index(args, "--runtime=sysbox-runc")
	if runtimeIdx < 0 {
		t.Fatalf("dind create argv is missing --runtime=sysbox-runc; got:\n%s", strings.Join(args, " "))
	}
	if runtimeIdx != len(args)-1 {
		t.Errorf("--runtime=sysbox-runc must stay the last assembled flag (before the image + command); got:\n%s", strings.Join(args, " "))
	}
	if pidsIdx := slices.Index(args, "--pids-limit"); pidsIdx < 0 || pidsIdx > runtimeIdx {
		t.Errorf("limit flags must precede --runtime=sysbox-runc; got:\n%s", strings.Join(args, " "))
	}
}

// containsSubsequence reports whether want appears in args as one contiguous
// run of tokens (a flag and its value must stay adjacent).
func containsSubsequence(args, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for i := 0; i+len(want) <= len(args); i++ {
		if slices.Equal(args[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// -- ticket #759: provider API key VALUES must never appear in argv ---------
//
// `docker exec -e NAME=value ...`/`docker run ... -e NAME=value ...` argv is
// readable by any host user via `ps` for the entire session (execAttach's
// syscall.Exec handoff never returns). The only call site that forwards a
// provider API key or CONTEXT7_API_KEY since #1201 is assembleExecEnv
// (per-exec attach path); Engine.assembleEnv (container-create path)
// forwards none. It must emit only the bare "-e NAME" token, letting the
// runtime CLI read the value from its own inherited environment instead.
// Assertions below use slices.Contains for an exact-token match against a
// bare "-e NAME" entry, as opposed to strings.Contains against the joined
// argv, which would also match the value-bearing "NAME=value" form.

// providerSecretEnvNames are the three host env vars whose VALUES must never
// appear in any assembled argv token (ticket #759's AC list).
var providerSecretEnvNames = []string{"CONTEXT7_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"}

// TestAssembleExecEnvAndAssembleEnv_NeverEmitProviderSecretValues is the
// core AC test: with distinct sentinel values set for all three provider
// secret names, neither assembleExecEnv (every agent) nor Engine.assembleEnv
// (which forwards no secret since #1201) may ever emit a sentinel value
// anywhere in their argv, or a "NAME=" prefixed token for any of the three
// names -- only the bare "-e NAME" form, and only from assembleExecEnv.
// Per-agent scoping (#490) is verified against the resolved secret set's
// forwardNames: opencode forwards
// ANTHROPIC_API_KEY+OPENAI_API_KEY, codex forwards OPENAI_API_KEY only,
// claude forwards neither -- CONTEXT7_API_KEY is unscoped (forwarded for
// every agent when set).
func TestAssembleExecEnvAndAssembleEnv_NeverEmitProviderSecretValues(t *testing.T) {
	sentinels := map[string]string{
		"CONTEXT7_API_KEY":  "sentinel-secret-value-context7",
		"ANTHROPIC_API_KEY": "sentinel-secret-value-anthropic",
		"OPENAI_API_KEY":    "sentinel-secret-value-openai",
	}
	for _, name := range providerSecretEnvNames {
		t.Setenv(name, sentinels[name])
	}

	cases := []struct {
		agent          string
		wantExecNames  []string // bare -e NAME tokens assembleExecEnv must emit
		wantExecAbsent []string // names assembleExecEnv must never emit at all
	}{
		{
			agent:          "claude",
			wantExecNames:  []string{"CONTEXT7_API_KEY"},
			wantExecAbsent: []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
		},
		{
			agent:          "codex",
			wantExecNames:  []string{"CONTEXT7_API_KEY", "OPENAI_API_KEY"},
			wantExecAbsent: []string{"ANTHROPIC_API_KEY"},
		},
		{
			agent:         "opencode",
			wantExecNames: []string{"CONTEXT7_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.agent, func(t *testing.T) {
			execArgs := assembleExecEnv(tc.agent, builtinSecretEnvSet())
			e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
			createArgs := e.assembleEnv(tc.agent, Scope{WorkspaceScope: "s"}, Options{}, false, DefaultSandboxPlugins())

			execJoined := strings.Join(execArgs, " ")
			createJoined := strings.Join(createArgs, " ")

			for _, name := range providerSecretEnvNames {
				secret := sentinels[name]
				if strings.Contains(execJoined, secret) {
					t.Errorf("assembleExecEnv(%q) leaks the %s sentinel value; got: %s", tc.agent, name, execJoined)
				}
				if strings.Contains(createJoined, secret) {
					t.Errorf("assembleEnv(%q) leaks the %s sentinel value; got: %s", tc.agent, name, createJoined)
				}
			}

			for _, name := range tc.wantExecNames {
				if !slices.Contains(execArgs, name) {
					t.Errorf("assembleExecEnv(%q) missing bare -e %s token; got: %v", tc.agent, name, execArgs)
				}
			}
			for _, name := range tc.wantExecAbsent {
				if strings.Contains(execJoined, name) {
					t.Errorf("assembleExecEnv(%q) must never forward %s (per-agent scoping, #490); got: %s", tc.agent, name, execJoined)
				}
			}

			// The create-time path forwards no secret at all since #1201
			// (CONTEXT7_API_KEY has no container-side consumer outside the
			// per-exec agent session), for every agent.
			if slices.Contains(createArgs, "CONTEXT7_API_KEY") {
				t.Errorf("assembleEnv(%q) must not emit a bare -e CONTEXT7_API_KEY token (no create-time forward, #1201); got: %v", tc.agent, createArgs)
			}

			for _, args := range [][]string{execArgs, createArgs} {
				for _, name := range providerSecretEnvNames {
					for _, tok := range args {
						if strings.HasPrefix(tok, name+"=") {
							t.Errorf("found a %q= prefixed token (value-bearing form) in %v; want the bare -e %s token only", name, args, name)
						}
					}
				}
			}
		})
	}
}

// TestAssembleExecEnvAndAssembleEnv_EmptyProviderKeys_OmitEntirely pins the
// non-empty gate (AC2): an explicitly empty host var must never emit even
// the bare -e NAME token -- both assembleExecEnv and assembleEnv only
// forward a name when its host value is set and non-empty.
func TestAssembleExecEnvAndAssembleEnv_EmptyProviderKeys_OmitEntirely(t *testing.T) {
	for _, name := range providerSecretEnvNames {
		t.Setenv(name, "")
	}

	for _, agent := range []string{"claude", "codex", "opencode"} {
		execArgs := assembleExecEnv(agent, builtinSecretEnvSet())
		e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
		createArgs := e.assembleEnv(agent, Scope{WorkspaceScope: "s"}, Options{}, false, DefaultSandboxPlugins())

		for _, name := range providerSecretEnvNames {
			if slices.Contains(execArgs, name) {
				t.Errorf("assembleExecEnv(%q) emitted %s with an empty host value, want entirely absent; got: %v", agent, name, execArgs)
			}
			if slices.Contains(createArgs, name) {
				t.Errorf("assembleEnv(%q) emitted %s with an empty host value, want entirely absent; got: %v", agent, name, createArgs)
			}
		}
	}
}

// -- ticket #1016: sandboxEnv.forward through the real launch plan ------------
//
// These drive DryRun, which shares resolveLaunchContext and planArgvs with a
// real launch (#620), so the argvs asserted here are the ones Launch builds.
// The black-box open/attach runs live in watch/open_test.go.

// forwardConfigBody renders a fleet config whose sandboxEnv.forward lists
// names.
func forwardConfigBody(names ...string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return `{"sandboxEnv":{"forward":[` + strings.Join(quoted, ",") + `]}}`
}

// forwardDryRunFixture is limitsDryRunFixture with the three built-in host keys
// emptied, so the attach argv carries only what a test configures; it returns
// the engine with a fresh stderr buffer.
func forwardDryRunFixture(t *testing.T) (*Engine, *bytes.Buffer) {
	t.Helper()
	eng, _ := limitsDryRunFixture(t, "docker", "", nil)
	setAllSecretHostKeys(t, func(string) string { return "" })
	stderr := &bytes.Buffer{}
	eng.Stderr = stderr
	return eng, stderr
}

func TestDryRun_ConfiguredForward_AttachArgvCarriesBareTokensForSetNamesOnly(t *testing.T) {
	eng, _ := forwardDryRunFixture(t)
	writeFleetConfig(t, forwardConfigBody("MY_THING", "TAVILY_API_KEY", "UNSET_THING", "EMPTY_THING"))
	t.Setenv("MY_THING", "sentinel-1")
	t.Setenv("TAVILY_API_KEY", "sentinel-2")
	t.Setenv("EMPTY_THING", "")

	plan, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}

	if got, want := bareEnvNames(plan.AttachArgv), []string{"MY_THING", "TAVILY_API_KEY"}; !slices.Equal(got, want) {
		t.Errorf("attach argv bare -e names = %v, want %v (set names only, config order)", got, want)
	}
}

// TestDryRun_ConfiguredForward_BuiltinDuplicateIsEmittedOnceInItsOwnPosition
// pins the duplicate rule: a configured built-in is emitted exactly once, at
// the built-in's position (before the configured-only names even when listed
// after them), and is forwarded to every agent, claude included.
func TestDryRun_ConfiguredForward_BuiltinDuplicateIsEmittedOnceInItsOwnPosition(t *testing.T) {
	eng, _ := forwardDryRunFixture(t)
	writeFleetConfig(t, forwardConfigBody("MY_THING", "OPENAI_API_KEY"))
	t.Setenv("CONTEXT7_API_KEY", "sentinel-c7")
	t.Setenv("OPENAI_API_KEY", "sentinel-openai")
	t.Setenv("MY_THING", "sentinel-thing")

	plan, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}

	want := []string{"CONTEXT7_API_KEY", "OPENAI_API_KEY", "MY_THING"}
	if got := bareEnvNames(plan.AttachArgv); !slices.Equal(got, want) {
		t.Errorf("attach argv bare -e names = %v, want %v (OPENAI_API_KEY once, built-in position, forwarded to claude)", got, want)
	}
}

// TestDryRun_ConfiguredForward_CreateArgvIsByteIdenticalWithAndWithoutConfig:
// configured names are per-exec only, so the create argv built from the same
// inputs must not change by a single token when a config appears.
func TestDryRun_ConfiguredForward_CreateArgvIsByteIdenticalWithAndWithoutConfig(t *testing.T) {
	eng, _ := forwardDryRunFixture(t)
	t.Setenv("MY_THING", "sentinel-thing")
	t.Setenv("TAVILY_API_KEY", "sentinel-tavily")
	t.Setenv("OPENAI_API_KEY", "sentinel-openai")

	writeFleetConfig(t, "")
	without, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun without config: %v", err)
	}
	if len(without.CreateArgv) == 0 {
		t.Fatalf("no create argv without config (the container is not running), the comparison would be vacuous")
	}

	writeFleetConfig(t, forwardConfigBody("MY_THING", "TAVILY_API_KEY", "OPENAI_API_KEY"))
	with, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun with config: %v", err)
	}

	if !slices.Equal(with.CreateArgv, without.CreateArgv) {
		t.Errorf("create argv differs with a sandboxEnv.forward config:\nwith:    %v\nwithout: %v", with.CreateArgv, without.CreateArgv)
	}
	if slices.Equal(with.AttachArgv, without.AttachArgv) {
		t.Errorf("attach argv did not change with the config; the forward was never applied: %v", with.AttachArgv)
	}
}

// TestDryRun_ConfiguredForward_NoValueAndNoNameEqualsInAnyOutput: with a
// sentinel value for each configured name (including the oddly named MY_THING
// and a built-in duplicate), neither the sentinel nor "NAME=" appears in the
// joined create argv, the joined attach argv or the dry-run text.
func TestDryRun_ConfiguredForward_NoValueAndNoNameEqualsInAnyOutput(t *testing.T) {
	eng, _ := forwardDryRunFixture(t)
	names := []string{"MY_THING", "TAVILY_API_KEY", "OPENAI_API_KEY"}
	writeFleetConfig(t, forwardConfigBody(names...))
	sentinels := map[string]string{}
	for _, name := range names {
		sentinels[name] = "sentinel-value-for-" + strings.ToLower(name)
		t.Setenv(name, sentinels[name])
	}

	plan, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	var text bytes.Buffer
	if err := plan.WriteText(&text); err != nil {
		t.Fatalf("WriteText: %v", err)
	}

	outputs := map[string]string{
		"create argv": strings.Join(plan.CreateArgv, " "),
		"attach argv": strings.Join(plan.AttachArgv, " "),
		"dry-run":     text.String(),
	}
	for label, out := range outputs {
		for _, name := range names {
			if strings.Contains(out, sentinels[name]) {
				t.Errorf("%s leaks the %s sentinel value:\n%s", label, name, out)
			}
			if strings.Contains(out, name+"=") {
				t.Errorf("%s carries a %s= value-bearing token:\n%s", label, name, out)
			}
		}
	}
	for _, name := range names {
		if strings.Contains(outputs["create argv"], name) {
			t.Errorf("create argv mentions the configured name %s; configured names are per-exec only", name)
		}
	}
}

// TestDryRun_ConfiguredForward_NextAttachReflectsTheChangedConfig: the config is
// re-read on every launch, so editing it between two attaches (same container,
// no recreate) changes the second attach argv.
func TestDryRun_ConfiguredForward_NextAttachReflectsTheChangedConfig(t *testing.T) {
	eng, _ := forwardDryRunFixture(t)
	t.Setenv("FIRST_ONE", "sentinel-1")
	t.Setenv("SECOND_ONE", "sentinel-2")

	writeFleetConfig(t, forwardConfigBody("FIRST_ONE"))
	first, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("first DryRun: %v", err)
	}
	if got, want := bareEnvNames(first.AttachArgv), []string{"FIRST_ONE"}; !slices.Equal(got, want) {
		t.Fatalf("first attach bare names = %v, want %v", got, want)
	}

	writeFleetConfig(t, forwardConfigBody("SECOND_ONE"))
	second, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("second DryRun: %v", err)
	}
	if got, want := bareEnvNames(second.AttachArgv), []string{"SECOND_ONE"}; !slices.Equal(got, want) {
		t.Errorf("second attach bare names = %v, want %v (the second config)", got, want)
	}
}

// TestDryRun_ConfiguredForward_SetThenUnset_HostStateAtExecTimeWins: a name set
// at one launch and unset at the next gives no token the second time, plus the
// one-line warning naming it.
func TestDryRun_ConfiguredForward_SetThenUnset_HostStateAtExecTimeWins(t *testing.T) {
	eng, stderr := forwardDryRunFixture(t)
	writeFleetConfig(t, forwardConfigBody("MY_THING"))

	t.Setenv("MY_THING", "sentinel")
	first, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("first DryRun: %v", err)
	}
	if !slices.Contains(bareEnvNames(first.AttachArgv), "MY_THING") {
		t.Fatalf("first attach lacks -e MY_THING: %v", first.AttachArgv)
	}
	if stderr.Len() != 0 {
		t.Fatalf("a set name must not warn, got stderr:\n%s", stderr)
	}

	t.Setenv("MY_THING", "")
	second, err := eng.DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("second DryRun (name now unset) must still proceed: %v", err)
	}
	if slices.Contains(bareEnvNames(second.AttachArgv), "MY_THING") {
		t.Errorf("second attach still carries -e MY_THING after the host unset it: %v", second.AttachArgv)
	}
	const wantWarning = "Warning: MY_THING is listed in sandboxEnv.forward but is unset or empty in this environment; not forwarding it\n"
	if stderr.String() != wantWarning {
		t.Errorf("stderr = %q, want exactly %q", stderr.String(), wantWarning)
	}
}

// TestResolveLaunchContext_MalformedForwardConfig_FailsBeforeRuntimeResolution:
// a malformed sandboxEnv.forward is a plain error returned before the container
// runtime is resolved or called, so create, attach and dry-run all make no
// runtime call.
func TestResolveLaunchContext_MalformedForwardConfig_FailsBeforeRuntimeResolution(t *testing.T) {
	_, callLog := limitsDryRunFixture(t, "docker", "", nil)
	writeFleetConfig(t, `{"sandboxEnv":{"forward":["FOO=s3cr3t-sentinel"]}}`)
	eng := &Engine{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}} // Runtime unset: resolution has not happened

	_, err := eng.resolveLaunchContext(Options{Agent: "claude"})
	if err == nil {
		t.Fatalf("resolveLaunchContext succeeded, want the config error")
	}
	if IsUsage(err) {
		t.Errorf("error %q is a usage error, want a plain error (exit 1)", err)
	}
	if !strings.Contains(err.Error(), "FOO=<redacted>") || strings.Contains(err.Error(), "s3cr3t-sentinel") {
		t.Errorf("error %q must show FOO=<redacted> and never the value", err)
	}
	if eng.Runtime != "" {
		t.Errorf("Runtime resolved to %q before the config error; the config read must precede runtime resolution", eng.Runtime)
	}
	if lines := readCallLog(t, callLog); len(lines) != 0 {
		t.Errorf("runtime calls made before the config error: %v", lines)
	}

	if _, err := eng.DryRun(Options{Agent: "claude"}); err == nil {
		t.Errorf("DryRun succeeded on a malformed sandboxEnv.forward, want the same hard error")
	}
}

// -- ticket #628: reuse-posture derivation/socket-matcher unit tests --------
//
// NOTE (red phase): deriveDindPosture, mountExposesHostSocket, reusePosture,
// reuseMount, reuseDindPosture, and the dindOn/dindOff/dindUnknown constants
// do not exist yet -- they land in launch.go in the next, non-red phase
// (ticket #628's Implementation Order step 2). Every reference to them below
// is therefore a compile error until that lands; that is the intended
// red-phase state (mirroring dryrun_test.go's historical #589 red-phase
// note), not a bug to fix by stubbing the implementation in this file.
//
// The tri-state type is named reuseDindPosture (not dindPosture) because
// audit.go already defines a function named dindPosture -- a distinct name
// avoids colliding with that existing identifier while keeping the plan's
// dindOn/dindOff/dindUnknown value names exactly as specified.

// TestDeriveDindPosture pins the tri-state derivation rules: an explicit
// cenci-sand.dind label is authoritative over every other signal (even a
// conflicting one), a legacy unlabeled container derives its posture from any
// one of the three independent create-time DinD signals, and an unrecognized
// label value is ambiguous -- never collapsed into the safest-looking case
// (watch/docs/go-gotchas.md #598).
func TestDeriveDindPosture(t *testing.T) {
	cases := []struct {
		name string
		p    reusePosture
		want reuseDindPosture
	}{
		{
			name: "label on is authoritative even with no other dind signals",
			p:    reusePosture{DindLabel: "on"},
			want: dindOn,
		},
		{
			name: "label off is authoritative even with a conflicting sysbox-runc runtime signal",
			p:    reusePosture{DindLabel: "off", Runtime: "sysbox-runc"},
			want: dindOff,
		},
		{
			name: "legacy unlabeled container derives on from the sysbox-runc runtime signal alone",
			p:    reusePosture{Runtime: "sysbox-runc"},
			want: dindOn,
		},
		{
			name: "legacy unlabeled container derives on from the CENCI_SANDBOX_DIND env signal alone",
			p:    reusePosture{DindEnv: true},
			want: dindOn,
		},
		{
			name: "legacy unlabeled container derives on from a /var/lib/docker storage mount alone",
			p:    reusePosture{Mounts: []reuseMount{{Source: "claude-cenci-dind-repo", Destination: "/var/lib/docker"}}},
			want: dindOn,
		},
		{
			name: "legacy unlabeled container with none of the three signals derives off",
			p:    reusePosture{Runtime: "runc", Mounts: []reuseMount{{Source: "workspace-vol", Destination: "/workspace"}}},
			want: dindOff,
		},
		{
			name: "unrecognized label value is ambiguous, not the safest-looking case (#598)",
			p:    reusePosture{DindLabel: "maybe"},
			want: dindUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deriveDindPosture(tc.p); got != tc.want {
				t.Errorf("deriveDindPosture(%+v) = %v, want %v", tc.p, got, tc.want)
			}
		})
	}
}

// TestMountExposesHostSocket pins the host-socket matcher: it flags a mount
// whose source OR destination basename is docker.sock/podman.sock, and it
// must not over-match the cenci socket-dir mount (a directory, not a
// *.sock file) or ordinary workspace/home mounts (plan Risks: over-broad
// socket match).
func TestMountExposesHostSocket(t *testing.T) {
	cases := []struct {
		name   string
		mounts []reuseMount
		want   bool
	}{
		{
			name:   "docker.sock source basename is flagged",
			mounts: []reuseMount{{Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock"}},
			want:   true,
		},
		{
			name:   "podman.sock destination basename is flagged",
			mounts: []reuseMount{{Source: "/run/user/1000/podman/podman.sock", Destination: "/run/podman/podman.sock"}},
			want:   true,
		},
		{
			name:   "the cenci socket directory mount is not flagged",
			mounts: []reuseMount{{Source: "/run/user/1000/cenci", Destination: cenciSocketMountDest}},
			want:   false,
		},
		{
			name:   "the workspace bind mount is not flagged",
			mounts: []reuseMount{{Source: "/home/user/repo", Destination: "/workspace"}},
			want:   false,
		},
		{
			name:   "the home volume mount is not flagged",
			mounts: []reuseMount{{Source: "claude-cenci-home-default", Destination: "/home/dev"}},
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := mountExposesHostSocket(tc.mounts); got != tc.want {
				t.Errorf("mountExposesHostSocket(%+v) = %v, want %v", tc.mounts, got, tc.want)
			}
		})
	}
}

// TestParseReusePosture_FailsClosedOnMalformedOrEmptyOutput is a direct unit
// test of parseReusePosture's boundary shapes -- justified despite this
// project's integration-first default because the exact "genuinely empty
// string" case this Critical finding calls out cannot be produced through
// the fake-runtime shell scripts' `${FAKE_REUSE_POSTURE:-default}`
// substitution (an empty env var value falls back to the default under
// that substitution form, same as unset), so an integration test cannot
// reach it. It pins the finding's core requirement: a truncated/garbled
// `inspect` response that still exits 0 must never silently collapse to
// the zero-value reusePosture{} (which derives to the fully permissive
// "no host socket, dindOff" outcome) -- it must return an error instead,
// exactly like containerStartupState's existing "unexpected container
// state" shape check (watch/docs/error-handling.md #572,
// watch/docs/go-gotchas.md #598).
func TestParseReusePosture_FailsClosedOnMalformedOrEmptyOutput(t *testing.T) {
	cases := []struct {
		name       string
		out        string
		wantErrSub string
	}{
		{
			name:       "genuinely empty output (exit 0, zero bytes) is rejected, not defaulted to the zero-value posture",
			out:        "",
			wantErrSub: "empty",
		},
		{
			name:       "a header line missing the expected pipe-delimited fields is rejected",
			out:        "garbage-no-pipes\n",
			wantErrSub: "malformed reuse posture header",
		},
		{
			name:       "a header line with only one pipe (missing the dind-env field) is rejected",
			out:        "off|runc\n",
			wantErrSub: "malformed reuse posture header",
		},
		{
			name:       "a mount line that fails to split on \"::\" is rejected rather than silently dropped",
			out:        "off|runc|0\nno-delimiter-here\n",
			wantErrSub: "malformed reuse posture mount line",
		},
		{
			name:       "a mount line with a second \"::\" is rejected, not split at the first one (#737)",
			out:        "off|runc|0\n/x::y::/repos/z\n",
			wantErrSub: "malformed reuse posture mount line",
		},
		{
			name:       "a source ending in ':' makes a \":::\" run that would hide a /repos destination, so it is rejected (#737)",
			out:        "off|runc|0\n/x:::/repos/y\n",
			wantErrSub: "malformed reuse posture mount line",
		},
		{
			name:       "a destination ending in ':' next to the delimiter is rejected too (#737)",
			out:        "off|runc|0\n/x:::/repos/y:\n",
			wantErrSub: "malformed reuse posture mount line",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseReusePosture(tc.out)
			if err == nil {
				t.Fatalf("parseReusePosture(%q) = nil error, want a fail-closed rejection", tc.out)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Errorf("parseReusePosture(%q) error = %q, want it to contain %q", tc.out, err.Error(), tc.wantErrSub)
			}
		})
	}
}

// TestParseReusePosture_ValidShapeStillParses is the happy-path companion to
// the fail-closed test above: a well-formed inspect response must still
// parse into the expected reusePosture fields, so the new validation doesn't
// reject legitimate output.
func TestParseReusePosture_ValidShapeStillParses(t *testing.T) {
	p, err := parseReusePosture("on|sysbox-runc|1\nworkspace-vol::/workspace\ndind-vol::/var/lib/docker\n")
	if err != nil {
		t.Fatalf("parseReusePosture: %v", err)
	}
	if p.DindLabel != "on" || p.Runtime != "sysbox-runc" || !p.DindEnv {
		t.Errorf("parseReusePosture header fields = %+v, want DindLabel=on Runtime=sysbox-runc DindEnv=true", p)
	}
	want := []reuseMount{
		{Source: "workspace-vol", Destination: "/workspace"},
		{Source: "dind-vol", Destination: "/var/lib/docker"},
	}
	if len(p.Mounts) != len(want) || p.Mounts[0] != want[0] || p.Mounts[1] != want[1] {
		t.Errorf("parseReusePosture mounts = %+v, want %+v", p.Mounts, want)
	}
}

// TestParseReusePosture_TrailingBlankLineFromRealDockerInspect_IsTolerated
// pins ticket #684's fix: real `docker inspect --format` appends its own
// trailing newline on top of the template's own per-mount "\n", so the
// captured stdout always ends with one blank line after the last mount (or
// right after the header when there are no mounts at all). Before this fix,
// parseReusePosture treated that blank line as a malformed mount line and
// rejected every reuse of a real, already-running container. A non-trailing
// malformed line must still fail closed exactly as before.
func TestParseReusePosture_TrailingBlankLineFromRealDockerInspect_IsTolerated(t *testing.T) {
	cases := []struct {
		name string
		out  string
		want reusePosture
	}{
		{
			name: "trailing blank line after mounts is trimmed, not rejected",
			out:  "off|runc|0\nworkspace-vol::/workspace\n\n",
			want: reusePosture{
				DindLabel: "off",
				Runtime:   "runc",
				Mounts:    []reuseMount{{Source: "workspace-vol", Destination: "/workspace"}},
			},
		},
		{
			name: "trailing blank line right after the header (no mounts) is trimmed, not rejected",
			out:  "off|runc|0\n\n",
			want: reusePosture{DindLabel: "off", Runtime: "runc"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := parseReusePosture(tc.out)
			if err != nil {
				t.Fatalf("parseReusePosture(%q): %v", tc.out, err)
			}
			if p.DindLabel != tc.want.DindLabel || p.Runtime != tc.want.Runtime || p.DindEnv != tc.want.DindEnv {
				t.Errorf("parseReusePosture(%q) header fields = %+v, want %+v", tc.out, p, tc.want)
			}
			if len(p.Mounts) != len(tc.want.Mounts) {
				t.Errorf("parseReusePosture(%q) Mounts = %+v, want %+v", tc.out, p.Mounts, tc.want.Mounts)
			}
			for i := range tc.want.Mounts {
				if i < len(p.Mounts) && p.Mounts[i] != tc.want.Mounts[i] {
					t.Errorf("parseReusePosture(%q) Mounts[%d] = %+v, want %+v", tc.out, i, p.Mounts[i], tc.want.Mounts[i])
				}
			}
		})
	}

	// A non-trailing malformed line must still fail closed even though the
	// output also carries the real trailing blank line.
	_, err := parseReusePosture("off|runc|0\nno-delimiter-here\n\n")
	if err == nil {
		t.Fatal("parseReusePosture with a non-trailing malformed mount line = nil error, want a fail-closed rejection even with the trailing blank line present")
	}
	if !strings.Contains(err.Error(), "malformed reuse posture mount line") {
		t.Errorf("parseReusePosture error = %q, want it to mention the malformed mount line", err.Error())
	}
}

// dindShutdownSentinelPath is the shutdown-sentinel file the dind-only
// keepalive TERM/INT trap must write (#630's Assumptions: hardcoded under
// /home/dev, mirroring the marker's own hardcoded root-phase path — never
// $HOME, since this runs as PID 1 inside the container where dev's home is
// always /home/dev).
const dindShutdownSentinelPath = "/home/dev/.cenci-dockerd-shutdown"

// buildRunArgvTrailingCommand builds a minimal argv via buildRunArgv and
// returns its trailing PID-1 command string (the argument right after
// "-c"), failing the test if the argv doesn't end in the expected
// "<image> -c <command>" shape.
func buildRunArgvTrailingCommand(t *testing.T, dindOn bool) string {
	t.Helper()
	home := t.TempDir()
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
	scope := Scope{
		ContainerName:     "claude-cenci-repo",
		VolumeName:        "claude-cenci-repo-home",
		DindVolumeName:    "claude-cenci-dind-repo",
		Hostname:          "cenci-repo",
		Image:             "claude-cenci-repo:latest",
		WorkspaceBindHost: t.TempDir(),
		Workdir:           "/workspace",
		WorkspaceScope:    "repo",
	}

	argv, err := e.buildRunArgv("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, scope, Options{Agent: "claude"}, home, dindOn, false, DefaultSandboxPlugins(), nil, nil)
	if err != nil {
		t.Fatalf("buildRunArgv(dindOn=%v): %v", dindOn, err)
	}
	if len(argv) < 3 || argv[len(argv)-2] != "-c" {
		t.Fatalf("buildRunArgv(dindOn=%v) argv does not end in \"-c\" <command>; got: %v", dindOn, argv)
	}
	return argv[len(argv)-1]
}

// TestBuildRunArgv_NonDind_KeepsExecSleepInfinityVerbatim pins the
// non-regression half of #630's keepalive change: a non-dind launch's
// trailing PID-1 command must stay byte-identical to today's
// "touch /tmp/cenci-ready && exec sleep infinity" — `exec` replaces bash
// entirely, which is fine (and cheaper) when there's no dind-only shutdown
// signal to trap.
func TestBuildRunArgv_NonDind_KeepsExecSleepInfinityVerbatim(t *testing.T) {
	got := buildRunArgvTrailingCommand(t, false)
	want := "touch /tmp/cenci-ready && exec sleep infinity"
	if got != want {
		t.Errorf("non-dind trailing command = %q, want %q verbatim", got, want)
	}
}

// TestBuildRunArgv_Dind_KeepaliveTrapsTermAndWritesSentinel pins #630's
// dind-only keepalive: it must still touch the readiness marker, but must
// NOT `exec sleep infinity` (exec would replace bash and make it unable to
// trap/handle TERM), must install a trap on TERM and INT that touches the
// shutdown-sentinel file dind.sh's sentinel-based classification reads
// (dindShutdownSentinelPath), and must still block indefinitely via some
// `sleep infinity` backgrounded and `wait`ed on (the standard trap-then-wait
// container keepalive shape), so a normal container lifetime doesn't exit
// early absent a signal.
func TestBuildRunArgv_Dind_KeepaliveTrapsTermAndWritesSentinel(t *testing.T) {
	got := buildRunArgvTrailingCommand(t, true)

	if !strings.Contains(got, "touch /tmp/cenci-ready") {
		t.Errorf("dind trailing command missing the readiness marker touch, got: %q", got)
	}
	if strings.Contains(got, "exec sleep infinity") {
		t.Errorf("dind trailing command must not `exec sleep infinity` (exec would replace bash, so it could never trap TERM to write the shutdown sentinel), got: %q", got)
	}
	if !strings.Contains(got, "trap") {
		t.Errorf("dind trailing command missing a `trap` installation, got: %q", got)
	}
	if !strings.Contains(got, "TERM") {
		t.Errorf("dind trailing command's trap must cover TERM (docker/podman stop's signal), got: %q", got)
	}
	if !strings.Contains(got, dindShutdownSentinelPath) {
		t.Errorf("dind trailing command's trap must write the shutdown sentinel at %q, got: %q", dindShutdownSentinelPath, got)
	}
	if !strings.Contains(got, "sleep infinity") {
		t.Errorf("dind trailing command must still block indefinitely (sleep infinity) absent a signal, got: %q", got)
	}
	if !strings.Contains(got, "wait") {
		t.Errorf("dind trailing command must `wait` on the backgrounded sleep so the trap fires while the shell blocks, got: %q", got)
	}
}

// TestBuildRunArgv_Dind_DoesNotLeakIntoNonDindLaunch is a sibling-instance
// regression: dind's keepalive changes must be strictly gated on dindOn —
// asserting both trailing commands in the same test guards against a future
// edit accidentally making the dind trap unconditional.
func TestBuildRunArgv_Dind_DoesNotLeakIntoNonDindLaunch(t *testing.T) {
	nonDind := buildRunArgvTrailingCommand(t, false)
	dind := buildRunArgvTrailingCommand(t, true)
	if nonDind == dind {
		t.Fatalf("non-dind and dind trailing commands must differ; both were: %q", nonDind)
	}
	if strings.Contains(nonDind, "trap") || strings.Contains(nonDind, dindShutdownSentinelPath) {
		t.Errorf("non-dind trailing command must not carry the dind-only TERM trap/sentinel, got: %q", nonDind)
	}
}

// -- ticket #1163 Q3: warnDockerdStartupFailure's read-failed warning ------
//
// NOTE (red phase): homeVolumeReadFailed and readHomeVolumeFile's new
// (string, homeVolumeReadStatus) signature do not exist yet — see
// diagnose_test.go's #1163 red-phase note. Every reference below is a
// compile error until Phase 4 lands them.

// warnDockerdStartupFailureEngine returns an Engine wired to a fake docker
// (writeFakeRuntime) via an absolute Runtime path — mirrors this file's own
// auditEngineWithFakeRuntime (faketest_test.go), but captures Stderr into a
// buffer instead of io.Discard since these tests assert on the printed
// warning text.
func warnDockerdStartupFailureEngine(t *testing.T) (*Engine, *bytes.Buffer) {
	t.Helper()
	fakeDir := t.TempDir()
	callLog := filepath.Join(fakeDir, "calls.txt")
	writeFakeRuntime(t, fakeDir, "docker", callLog)
	var stderr bytes.Buffer
	return &Engine{Runtime: filepath.Join(fakeDir, "docker"), Stderr: &stderr}, &stderr
}

// TestWarnDockerdStartupFailure_ReadFailed_PrintsDistinctWarning pins Q3: a
// docker/podman daemon failure while reading the dockerd-startup-error
// marker (exit 125) must print a distinct, non-fatal warning naming the read
// failure — separate wording from the marker-PRESENT warning ("failed to
// start"), and it must never block the (already-succeeded) attach.
func TestWarnDockerdStartupFailure_ReadFailed_PrintsDistinctWarning(t *testing.T) {
	e, stderr := warnDockerdStartupFailureEngine(t)
	t.Setenv("FAKE_DOCKERD_MARKER_EXIT", "125")

	ctx := launchCtx{DindOn: true, Scope: Scope{VolumeName: "claude-cenci-home-test", Image: "cenci-sandbox:test"}}
	e.warnDockerdStartupFailure(ctx)

	out := stderr.String()
	if !strings.Contains(out, "read failed") {
		t.Errorf("expected a distinct read-failure warning naming the read failure, got:\n%s", out)
	}
	if strings.Contains(out, "failed to start") {
		t.Errorf("expected wording distinct from the marker-PRESENT warning (\"failed to start\"), got:\n%s", out)
	}
}

// TestWarnDockerdStartupFailure_LegitimatelyAbsent_NoWarning is the sibling
// non-regression: a legitimately absent marker (exit 1, as `cat` returns for
// a missing file) must print nothing at all, exactly like today.
func TestWarnDockerdStartupFailure_LegitimatelyAbsent_NoWarning(t *testing.T) {
	e, stderr := warnDockerdStartupFailureEngine(t)
	t.Setenv("FAKE_DOCKERD_MARKER_EXIT", "1")

	ctx := launchCtx{DindOn: true, Scope: Scope{VolumeName: "claude-cenci-home-test", Image: "cenci-sandbox:test"}}
	e.warnDockerdStartupFailure(ctx)

	if out := stderr.String(); out != "" {
		t.Errorf("expected no warning for a legitimately absent marker, got:\n%s", out)
	}
}

// TestWarnDockerdStartupFailure_ControlAndBidiBytesInMarker_NotInStderr pins
// item 9/11: a control/bidi payload in the marker-PRESENT case must never
// reach Stderr raw — the same multi-line sanitizer applied at the
// readHomeVolumeFile chokepoint must cover this call site too.
func TestWarnDockerdStartupFailure_ControlAndBidiBytesInMarker_NotInStderr(t *testing.T) {
	e, stderr := warnDockerdStartupFailureEngine(t)
	payload := "boom \x1b[2J \x7f \u202e attack"
	t.Setenv("FAKE_DOCKERD_MARKER", payload)

	ctx := launchCtx{DindOn: true, Scope: Scope{VolumeName: "claude-cenci-home-test", Image: "cenci-sandbox:test"}}
	e.warnDockerdStartupFailure(ctx)

	out := stderr.String()
	for _, bad := range []string{"\x1b", "\x7f", "\u202e"} {
		if strings.Contains(out, bad) {
			t.Errorf("expected no raw control/bidi byte %q in warnDockerdStartupFailure stderr, got:\n%q", bad, out)
		}
	}
}

// TestWarnDockerdStartupFailure_EmbeddedNewlineInMarker_RenderedSingleLine
// pins #1163's security-review Fix 2: this warning is a genuinely
// single-line stderr message, but the dockerd-startup-error marker is
// container-writable — a compromised container could otherwise embed a "\n"
// to forge a second, standalone line of terminal output that looks like a
// separate, legitimate warning. No "\n" byte may survive into the printed
// warning — content that followed the embedded newline in the marker is
// still expected to appear (the sanitizer strips the "\n", it doesn't drop
// content), just glued onto the same line with no separator.
func TestWarnDockerdStartupFailure_EmbeddedNewlineInMarker_RenderedSingleLine(t *testing.T) {
	e, stderr := warnDockerdStartupFailureEngine(t)
	t.Setenv("FAKE_DOCKERD_MARKER", "dockerd exited with status 1\nWarning: forged second line")

	ctx := launchCtx{DindOn: true, Scope: Scope{VolumeName: "claude-cenci-home-test", Image: "cenci-sandbox:test"}}
	e.warnDockerdStartupFailure(ctx)

	out := stderr.String()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 {
		t.Errorf("expected the warning to render as exactly one physical line despite the marker's embedded newline, got %d lines:\n%q", len(lines), out)
	}
	if len(lines) == 1 && lines[0] == "Warning: forged second line" {
		t.Errorf("the marker's embedded \"\\n\" forged a standalone warning line; got:\n%q", out)
	}
}

// -- ticket #1252: per-launch ID, recorded on the launching pane -------------
//
// tagLaunchPane is the launch-time step that records @cenci-launch-id,
// @cenci-container and @cenci-runtime on $TMUX_PANE through the pane's own
// socket and hands back the per-exec env args carrying CENCI_LAUNCH_ID, but
// only when all three sets succeeded. The tmux call goes through the
// setPaneOption seam, so these tests never reach a real tmux server; the
// end-to-end wiring (the attach line carries the same ID that was set, the run
// line never does) is asserted black-box in open_test.go.

const (
	// launchTestSocket and launchTestPane are what $TMUX / $TMUX_PANE hold in
	// the tagging tests: the first comma-separated field of $TMUX is the
	// socket path, exactly as hostTmuxSocket reads it.
	launchTestSocket = "/tmp/tmux-1000/cenci"
	launchTestPane   = "%7"
	launchIDEnvName  = "CENCI_LAUNCH_ID"
	// runLaunchIDEnvName is the variable `cenci run` uses to hand `cenci open`
	// the launch ID it generated (#1658); pinned here as a literal so the test
	// fails if the contract name changes.
	runLaunchIDEnvName = "CENCI_RUN_LAUNCH_ID"
	// suppliedLaunchID is a well-formed value a caller supplies: 32 lowercase hex.
	suppliedLaunchID = "0123456789abcdef0123456789abcdef"
	containerEnvName = "CENCI_SANDBOX_CONTAINER"
	runtimeEnvName   = "CENCI_SANDBOX_RUNTIME"

	optLaunchID  = "@cenci-launch-id"
	optContainer = "@cenci-container"
	optRuntime   = "@cenci-runtime"
)

// launchIDPattern is the contract for a launch ID: 32 lowercase hex.
var launchIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// launchTestAgents are the agents every launch-ID test runs for (AC8).
var launchTestAgents = []string{"claude", "codex"}

// unusableTmuxContexts are the $TMUX / $TMUX_PANE combinations in which a real
// launch cannot tag its pane (and so injects no launch ID).
var unusableTmuxContexts = []struct {
	name       string
	tmux, pane string
}{
	{"TMUX unset", "", launchTestPane},
	{"TMUX_PANE unset", launchTestSocket + ",4242,0", ""},
	{"TMUX_PANE malformed", launchTestSocket + ",4242,0", "pane-7"},
	{"TMUX socket not absolute", "relative/socket,4242,0", launchTestPane},
}

// installPaneOptionRecorder swaps the setPaneOption seam for a recorder for
// the test's duration.
func installPaneOptionRecorder(t *testing.T) *tmuxtest.PaneOptionRecorder {
	t.Helper()
	rec := &tmuxtest.PaneOptionRecorder{}
	orig := setPaneOption
	setPaneOption = rec.SetPaneOption
	t.Cleanup(func() { setPaneOption = orig })
	return rec
}

// inTmux points $TMUX / $TMUX_PANE at the test socket and pane.
func inTmux(t *testing.T) {
	t.Helper()
	t.Setenv("TMUX", launchTestSocket+",4242,0")
	t.Setenv("TMUX_PANE", launchTestPane)
	// A host session started by `cenci run` may carry a supplied launch ID in
	// its environment; the tests that expect a freshly generated ID must not
	// inherit it (watch/docs/test-isolation.md). Empty counts as unset.
	t.Setenv(runLaunchIDEnvName, "")
}

// inHerdrTerminal makes the process a direct Herdr Core terminal: a terminal id
// and no tmux pane identity at all. The terminal label write and the watchdog
// start are recorded and succeed (#1884), so no test reaches a real Core.
func inHerdrTerminal(t *testing.T) {
	t.Helper()
	installHerdrRecorder(t)
	t.Setenv("HC_TERMINAL_ID", "t1")
	t.Setenv("HC_TERMINAL_SOCKET", testCoreSocket)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv(runLaunchIDEnvName, "")
}

// attachArgvWithTag assembles the agent-attach argv exactly as a launch does:
// the per-exec env plus whatever tagLaunchPane returned.
func attachArgvWithTag(agent, container string, tag []string) []string {
	execEnv := append(assembleExecEnv(agent, builtinSecretEnvSet()), tag...)
	return buildAgentExecArgv(container, agent, buildAgentCmdArgs(agent, DefaultModel(agent)), execEnv, Options{Agent: agent})
}

// envTokens returns every "<name>=<value>" token of argv that is passed as an
// "-e" value.
func envTokens(argv []string, name string) []string {
	var out []string
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-e" && strings.HasPrefix(argv[i+1], name+"=") {
			out = append(out, argv[i+1])
		}
	}
	return out
}

// launchIDEnvTokens returns every "CENCI_LAUNCH_ID=<value>" token of argv that
// is passed as an "-e" value.
func launchIDEnvTokens(argv []string) []string {
	return envTokens(argv, launchIDEnvName)
}

// launchTripleEnvNames are the three per-exec variables a successfully tagged
// launch exports (#1292): the launch ID plus the container and runtime the
// recorded launch lives in.
var launchTripleEnvNames = []string{launchIDEnvName, containerEnvName, runtimeEnvName}

// requireNoLaunchTriple fails the test when argv carries any of the three
// launch variables.
func requireNoLaunchTriple(t *testing.T, argv []string, context string) {
	t.Helper()
	for _, name := range launchTripleEnvNames {
		if got := envTokens(argv, name); len(got) != 0 {
			t.Errorf("%s: argv carries %v, want no %s", context, got, name)
		}
	}
}

// requireSingleLineWarning fails the test unless stderr is exactly one
// "Warning:" line.
func requireSingleLineWarning(t *testing.T, stderr string) {
	t.Helper()
	if !strings.HasPrefix(stderr, "Warning:") || strings.Count(strings.TrimSuffix(stderr, "\n"), "\n") != 0 {
		t.Errorf("stderr = %q, want exactly one single-line \"Warning:\" message", stderr)
	}
}

// AC1: a launch inside tmux sets the three pane options on $TMUX_PANE through
// the pane's own socket and injects CENCI_LAUNCH_ID=<the same 32-hex value> in
// the exec env -- for both agents and both supported runtimes.
func TestTagLaunchPane_SetsThreePaneOptionsAndInjectsTheSameIDInTheExecEnv(t *testing.T) {
	for _, agent := range launchTestAgents {
		for _, runtime := range []string{"docker", "podman"} {
			t.Run(agent+"/"+runtime, func(t *testing.T) {
				inTmux(t)
				rec := installPaneOptionRecorder(t)
				var stderr bytes.Buffer
				e := &Engine{Runtime: runtime, Stderr: &stderr}
				container := agent + "-cenci-repo"

				tag := e.tagLaunchPane(container)

				for _, c := range rec.Calls {
					if c.Socket != launchTestSocket || c.Pane != launchTestPane {
						t.Errorf("option %s set on socket %q pane %q, want the launching pane %s on its own socket %s", c.Key, c.Socket, c.Pane, launchTestPane, launchTestSocket)
					}
				}
				values := rec.Values()
				if len(rec.Calls) != 3 || len(values) != 3 {
					t.Fatalf("pane option calls = %+v, want exactly the three options %s, %s, %s", rec.Calls, optLaunchID, optContainer, optRuntime)
				}
				id := values[optLaunchID]
				if !launchIDPattern.MatchString(id) {
					t.Errorf("%s = %q, want 32 lowercase hex characters", optLaunchID, id)
				}
				if values[optContainer] != container {
					t.Errorf("%s = %q, want %q", optContainer, values[optContainer], container)
				}
				if values[optRuntime] != runtime {
					t.Errorf("%s = %q, want %q", optRuntime, values[optRuntime], runtime)
				}

				argv := attachArgvWithTag(agent, container, tag)
				if got := launchIDEnvTokens(argv); !slices.Equal(got, []string{launchIDEnvName + "=" + id}) {
					t.Errorf("attach argv CENCI_LAUNCH_ID tokens = %v, want exactly [%s=%s] (the value recorded on the pane); argv: %v", got, launchIDEnvName, id, argv)
				}
				// #1292: the container and runtime travel in the same per-exec env,
				// with exactly the values recorded on the pane.
				if got := envTokens(argv, containerEnvName); !slices.Equal(got, []string{containerEnvName + "=" + container}) {
					t.Errorf("attach argv %s tokens = %v, want exactly [%s=%s]; argv: %v", containerEnvName, got, containerEnvName, container, argv)
				}
				if got := envTokens(argv, runtimeEnvName); !slices.Equal(got, []string{runtimeEnvName + "=" + runtime}) {
					t.Errorf("attach argv %s tokens = %v, want exactly [%s=%s]; argv: %v", runtimeEnvName, got, runtimeEnvName, runtime, argv)
				}
				if stderr.Len() != 0 {
					t.Errorf("a fully tagged launch printed %q, want no warning", stderr.String())
				}
			})
		}
	}
}

// Every launch gets a fresh ID: two launches in the same pane differ, and each
// ID is the one recorded for that launch.
func TestTagLaunchPane_EveryLaunchGetsAFreshID(t *testing.T) {
	for _, agent := range launchTestAgents {
		t.Run(agent, func(t *testing.T) {
			inTmux(t)
			rec := installPaneOptionRecorder(t)
			e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
			container := agent + "-cenci-repo"

			first := launchIDEnvTokens(attachArgvWithTag(agent, container, e.tagLaunchPane(container)))
			firstRecorded := rec.Values()[optLaunchID]
			second := launchIDEnvTokens(attachArgvWithTag(agent, container, e.tagLaunchPane(container)))
			secondRecorded := rec.Values()[optLaunchID]

			if len(first) != 1 || len(second) != 1 {
				t.Fatalf("launch ID env tokens = %v then %v, want one each", first, second)
			}
			if first[0] == second[0] {
				t.Errorf("two launches carried the same %s", first[0])
			}
			if first[0] != launchIDEnvName+"="+firstRecorded || second[0] != launchIDEnvName+"="+secondRecorded {
				t.Errorf("env %v / %v do not match the recorded IDs %q / %q", first, second, firstRecorded, secondRecorded)
			}
		})
	}
}

// AC1: if setting any one of the three options fails, no CENCI_LAUNCH_ID is
// injected (a half-tagged pane must never look launch-ID-live) and a
// single-line warning is printed.
func TestTagLaunchPane_AnyFailedOptionMeansNoIDAndAWarning(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "outer-terminal")
	for _, agent := range launchTestAgents {
		for _, failing := range []string{optLaunchID, optContainer, optRuntime} {
			t.Run(agent+"/"+failing, func(t *testing.T) {
				inTmux(t)
				rec := installPaneOptionRecorder(t)
				rec.ErrByKey = map[string]error{failing: errors.New("tmux: unknown option")}
				var stderr bytes.Buffer
				e := &Engine{Runtime: "docker", Stderr: &stderr}
				container := agent + "-cenci-repo"

				tag := e.tagLaunchPane(container)

				if len(rec.Calls) == 0 {
					t.Fatalf("no pane option was attempted, so the failure path was not exercised")
				}
				requireNoLaunchTriple(t, attachArgvWithTag(agent, container, tag), "setting "+failing+" failed")
				requireSingleLineWarning(t, stderr.String())
			})
		}
	}
}

// The launch ID is written LAST: a partial failure must never overwrite the
// launch ID a previous live launch on the same pane recorded, so a failed
// container or runtime set leaves @cenci-launch-id untouched (never attempted).
func TestTagLaunchPane_LaunchIDIsWrittenLastAndNeverAfterAFailedSet(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		inTmux(t)
		rec := installPaneOptionRecorder(t)
		e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}

		e.tagLaunchPane("claude-cenci-repo")

		var keys []string
		for _, c := range rec.Calls {
			keys = append(keys, c.Key)
		}
		if want := []string{optContainer, optRuntime, optLaunchID}; !slices.Equal(keys, want) {
			t.Errorf("pane options written in order %v, want %v (launch ID last)", keys, want)
		}
	})
	for _, failing := range []string{optContainer, optRuntime} {
		t.Run("failed "+failing+" never writes the launch ID", func(t *testing.T) {
			inTmux(t)
			rec := installPaneOptionRecorder(t)
			rec.ErrByKey = map[string]error{failing: errors.New("tmux: unknown option")}
			e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}

			e.tagLaunchPane("claude-cenci-repo")

			if len(rec.Calls) == 0 {
				t.Fatalf("no pane option was attempted, so the failure path was not exercised")
			}
			for _, c := range rec.Calls {
				if c.Key == optLaunchID {
					t.Errorf("%s was written although setting %s failed; calls: %+v", optLaunchID, failing, rec.Calls)
				}
			}
		})
	}
}

// AC1: outside tmux (no $TMUX) nothing is tagged -- no tmux call at all, no ID
// in the exec env, and a warning is printed. The same holds when $TMUX_PANE is
// not a pane id or $TMUX does not name an absolute socket path.
func TestTagLaunchPane_OutsideTmuxMakesNoTmuxCallInjectsNoIDAndWarns(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "outer-terminal")
	for _, agent := range launchTestAgents {
		for _, tc := range unusableTmuxContexts {
			t.Run(agent+"/"+tc.name, func(t *testing.T) {
				t.Setenv("TMUX", tc.tmux)
				t.Setenv("TMUX_PANE", tc.pane)
				rec := installPaneOptionRecorder(t)
				var stderr bytes.Buffer
				e := &Engine{Runtime: "docker", Stderr: &stderr}
				container := agent + "-cenci-repo"

				tag := e.tagLaunchPane(container)

				if len(rec.Calls) != 0 {
					t.Errorf("tmux was called outside a usable tmux pane: %+v", rec.Calls)
				}
				requireNoLaunchTriple(t, attachArgvWithTag(agent, container, tag), "outside a usable tmux pane")
				requireSingleLineWarning(t, stderr.String())
			})
		}
	}
}

// -- ticket #1658: a launch ID supplied by `cenci run` ------------------------

// A valid CENCI_RUN_LAUNCH_ID is the ID recorded on the tmux pane (the three
// options, launch ID still written last) and the ID in the exec env, in place
// of a generated one.
func TestTagLaunchPane_SuppliedRunLaunchIDIsTheRecordedAndInjectedIDOnTmux(t *testing.T) {
	for _, agent := range launchTestAgents {
		t.Run(agent, func(t *testing.T) {
			inTmux(t)
			t.Setenv(runLaunchIDEnvName, suppliedLaunchID)
			rec := installPaneOptionRecorder(t)
			var stderr bytes.Buffer
			e := &Engine{Runtime: "docker", Stderr: &stderr}
			container := agent + "-cenci-repo"

			tag := e.tagLaunchPane(container)

			var keys []string
			for _, c := range rec.Calls {
				keys = append(keys, c.Key)
			}
			if want := []string{optContainer, optRuntime, optLaunchID}; !slices.Equal(keys, want) {
				t.Fatalf("pane options written in order %v, want %v (launch ID still last)", keys, want)
			}
			values := rec.Values()
			if values[optLaunchID] != suppliedLaunchID {
				t.Errorf("%s = %q, want the supplied %q", optLaunchID, values[optLaunchID], suppliedLaunchID)
			}
			if values[optContainer] != container || values[optRuntime] != "docker" {
				t.Errorf("container/runtime options = %q/%q, want %q/docker", values[optContainer], values[optRuntime], container)
			}
			argv := attachArgvWithTag(agent, container, tag)
			if got := launchIDEnvTokens(argv); !slices.Equal(got, []string{launchIDEnvName + "=" + suppliedLaunchID}) {
				t.Errorf("attach argv CENCI_LAUNCH_ID tokens = %v, want exactly [%s=%s]", got, launchIDEnvName, suppliedLaunchID)
			}
			if stderr.Len() != 0 {
				t.Errorf("a fully tagged launch printed %q, want no warning", stderr.String())
			}
		})
	}
}

// On a direct Herdr Core terminal there is no pane to tag: the supplied ID goes
// into the exec env with the container and runtime, and tmux is never called.
func TestTagLaunchPane_SuppliedRunLaunchIDIsTheInjectedIDOnAHerdrTerminal(t *testing.T) {
	for _, agent := range launchTestAgents {
		t.Run(agent, func(t *testing.T) {
			inHerdrTerminal(t)
			t.Setenv(runLaunchIDEnvName, suppliedLaunchID)
			rec := installPaneOptionRecorder(t)
			var stderr bytes.Buffer
			e := &Engine{Runtime: "podman", Stderr: &stderr}
			container := agent + "-cenci-repo"

			tag := e.tagLaunchPane(container)

			if len(rec.Calls) != 0 {
				t.Errorf("tmux was called on a Herdr terminal: %+v", rec.Calls)
			}
			argv := attachArgvWithTag(agent, container, tag)
			if got := launchIDEnvTokens(argv); !slices.Equal(got, []string{launchIDEnvName + "=" + suppliedLaunchID}) {
				t.Errorf("attach argv CENCI_LAUNCH_ID tokens = %v, want exactly [%s=%s]", got, launchIDEnvName, suppliedLaunchID)
			}
			if got := envTokens(argv, containerEnvName); !slices.Equal(got, []string{containerEnvName + "=" + container}) {
				t.Errorf("attach argv %s tokens = %v, want exactly [%s=%s]", containerEnvName, got, containerEnvName, container)
			}
			if got := envTokens(argv, runtimeEnvName); !slices.Equal(got, []string{runtimeEnvName + "=podman"}) {
				t.Errorf("attach argv %s tokens = %v, want exactly [%s=podman]", runtimeEnvName, got, runtimeEnvName)
			}
			if stderr.Len() != 0 {
				t.Errorf("a tracked Herdr launch printed %q, want no warning", stderr.String())
			}
		})
	}
}

// Without the variable (unset or empty) every launch still gets its own fresh
// generated ID, on tmux and on a Herdr terminal alike.
func TestTagLaunchPane_WithoutRunLaunchIDEveryLaunchStillGetsAFreshGeneratedID(t *testing.T) {
	setups := map[string]func(t *testing.T){"tmux": inTmux, "herdr": inHerdrTerminal}
	for name, setup := range setups {
		for _, state := range []string{"unset", "empty"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				setup(t)
				if state == "unset" {
					if err := os.Unsetenv(runLaunchIDEnvName); err != nil {
						t.Fatal(err)
					}
				}
				installPaneOptionRecorder(t)
				e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}

				first := launchIDEnvTokens(attachArgvWithTag("claude", "claude-cenci-repo", e.tagLaunchPane("claude-cenci-repo")))
				second := launchIDEnvTokens(attachArgvWithTag("claude", "claude-cenci-repo", e.tagLaunchPane("claude-cenci-repo")))

				if len(first) != 1 || len(second) != 1 {
					t.Fatalf("launch ID env tokens = %v then %v, want one each", first, second)
				}
				if first[0] == second[0] {
					t.Errorf("two launches carried the same %s", first[0])
				}
				for _, tok := range []string{first[0], second[0]} {
					if id := strings.TrimPrefix(tok, launchIDEnvName+"="); !launchIDPattern.MatchString(id) {
						t.Errorf("%s: id %q, want 32 lowercase hex", tok, id)
					}
				}
			})
		}
	}
}

// -- ticket #737: `cenci open --add-dir` argv shape ------------------------
//
// Pure argv-shape tests: the resolver's filesystem behavior is covered against
// real directories in adddir_test.go, and the end-to-end exec lines in the
// black-box sandbox_open_test.go. These pin the two places a regression would
// otherwise hide: the create argv's exact -v pairs and the position of the
// forwarded agent tokens relative to the per-agent flags and the passthrough.

var addDirTestMounts = []addDirMount{
	{Host: "/srv/alpha", Container: "/repos/alpha"},
	{Host: "/data/beta-repo", Container: "/repos/beta-repo"},
}

// reposVolumeValues returns, in order, every "-v" value of args whose
// container side is under /repos/.
func reposVolumeValues(args []string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-v" && strings.Contains(args[i+1], ":/repos/") {
			out = append(out, args[i+1])
		}
	}
	return out
}

func TestAddDirAssembleRunArgs_TwoDirsGetExactReadWriteVolumePairs(t *testing.T) {
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
	scope := limitsTestScope(t)

	args, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, scope, Options{Agent: "claude"}, t.TempDir(), false, false, DefaultSandboxPlugins(), addDirTestMounts, nil)
	if err != nil {
		t.Fatalf("assembleRunArgs: %v", err)
	}

	want := []string{"/srv/alpha:/repos/alpha", "/data/beta-repo:/repos/beta-repo"}
	if got := reposVolumeValues(args); !slices.Equal(got, want) {
		t.Errorf("-v pairs under /repos = %q, want exactly %q (read-write: no :ro suffix)", got, want)
	}
	if !slices.Contains(args, scope.WorkspaceBindHost+":/workspace") {
		t.Errorf("the primary workspace bind must stay in place, got:\n%s", strings.Join(args, " "))
	}
}

func TestAddDirAssembleRunArgs_NoAddDirsMountsNothingUnderRepos(t *testing.T) {
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}

	args, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, limitsTestScope(t), Options{Agent: "claude"}, t.TempDir(), false, false, DefaultSandboxPlugins(), nil, nil)
	if err != nil {
		t.Fatalf("assembleRunArgs: %v", err)
	}
	if got := reposVolumeValues(args); len(got) != 0 {
		t.Errorf("a launch without --add-dir mounted %q under /repos", got)
	}
}

func TestAddDirAgentCmdArgsFor_ClaudeAndCodexForwardOneSingleTokenFlagPerDirAfterModel(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			ctx := launchCtx{Agent: agent, Model: DefaultModel(agent), AddDirs: addDirTestMounts}

			got := agentCmdArgsFor(ctx)

			want := append(buildAgentCmdArgs(agent, ctx.Model), "--add-dir=/repos/alpha", "--add-dir=/repos/beta-repo")
			if !slices.Equal(got, want) {
				t.Errorf("agentCmdArgsFor(%s) = %q, want the per-agent flags then one --add-dir=<container> token per dir: %q", agent, got, want)
			}
			if got[len(got)-3] != DefaultModel(agent) {
				t.Errorf("tokens must follow `--model %s`, got %q", DefaultModel(agent), got)
			}
		})
	}
}

func TestAddDirAgentCmdArgsFor_NoAddDirsIsExactlyThePerAgentFlags(t *testing.T) {
	for _, agent := range launchTestAgents {
		ctx := launchCtx{Agent: agent, Model: DefaultModel(agent)}
		if got, want := agentCmdArgsFor(ctx), buildAgentCmdArgs(agent, ctx.Model); !slices.Equal(got, want) {
			t.Errorf("agentCmdArgsFor(%s) = %q, want unchanged %q", agent, got, want)
		}
	}
}

func TestAddDirAttachArgv_PositionalPromptFollowsTheLastTokenSoItIsNotReadAsADirectory(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			ctx := launchCtx{Agent: agent, Model: DefaultModel(agent), AddDirs: addDirTestMounts}
			opts := Options{Agent: agent, AgentArgs: []string{"fix the flaky test", "--resume"}}

			argv := buildAgentExecArgv("c", agent, agentCmdArgsFor(ctx), nil, opts)

			tail := argv[len(argv)-4:]
			want := []string{"--add-dir=/repos/alpha", "--add-dir=/repos/beta-repo", "fix the flaky test", "--resume"}
			if !slices.Equal(tail, want) {
				t.Errorf("argv tail = %q, want the last --add-dir= token immediately followed by the passthrough args %q", tail, want)
			}
			for _, tok := range argv {
				if tok == "--add-dir" {
					t.Errorf("a bare two-token --add-dir would swallow the positional prompt; argv = %q", argv)
				}
			}
		})
	}
}

// #1455 AC4: a Codex passthrough that starts with `exec` (the finite ci-repair
// template) gets the sandbox permission flags and the model after `exec`, the
// position `codex exec` accepts; the flag set itself is unchanged. Any
// --add-dir tokens are agent flags too, so they follow `exec` as well. #2101:
// with a /dev/null stdin, which the stream formatter gives its child, it
// attaches with neither -i nor -t.
func TestCodexExecPassthroughPlacesAgentFlagsAfterExec(t *testing.T) {
	setLauncherStdin(t, stdinOther)
	const bin = "/opt/cenci-agent/current/node_modules/.bin/codex"
	const prompt = "$cenci:ci-repair 42 PR #42 (b) has failing CI checks: lint."
	opts := Options{Agent: "codex", AgentArgs: []string{"exec", "--json", prompt}}

	argv := buildAgentExecArgv("c", "codex", agentCmdArgsFor(launchCtx{Agent: "codex", Model: "gpt-x"}), nil, opts)
	want := []string{"exec", "c", bin, "exec",
		"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--model", "gpt-x", "--json", prompt}
	if !slices.Equal(argv, want) {
		t.Errorf("codex exec argv = %q, want %q", argv, want)
	}

	argv = buildAgentExecArgv("c", "codex", agentCmdArgsFor(launchCtx{Agent: "codex", Model: "gpt-x", AddDirs: addDirTestMounts}), nil, opts)
	want = []string{"exec", "c", bin, "exec",
		"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--model", "gpt-x",
		"--add-dir=/repos/alpha", "--add-dir=/repos/beta-repo", "--json", prompt}
	if !slices.Equal(argv, want) {
		t.Errorf("codex exec argv with --add-dir = %q, want %q", argv, want)
	}
}

// setLauncherStdin makes the launcher see kind as its own stdin for one test.
func setLauncherStdin(t *testing.T, kind stdinKind) {
	t.Helper()
	old := launcherStdin
	launcherStdin = func() stdinKind { return kind }
	t.Cleanup(func() { launcherStdin = old })
}

// #2101: the attach flags of a Codex `exec` passthrough follow the launcher's own
// stdin. A terminal keeps Ctrl+C for a hand-typed run, a pipe or file has input
// to forward, and anything else gets neither: `codex exec` waits for an open
// stdin to close before it starts. No other attach consults stdin.
func TestCodexExecPassthroughAttachFlagFollowsTheLauncherStdin(t *testing.T) {
	const codexBin = "/opt/cenci-agent/current/node_modules/.bin/codex"
	const claudeBin = "/opt/cenci-agent/current/node_modules/.bin/claude"
	for _, tc := range []struct {
		name  string
		stdin stdinKind
		flags []string
	}{
		{"terminal", stdinTerminal, []string{"-it"}},
		{"pipe or file", stdinData, []string{"-i"}},
		{"anything else", stdinOther, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setLauncherStdin(t, tc.stdin)

			argv := buildAgentExecArgv("c", "codex", nil, nil, Options{Agent: "codex", AgentArgs: []string{"exec", "p"}})
			want := append(append([]string{"exec"}, tc.flags...), "c", codexBin, "exec", "p")
			if !slices.Equal(argv, want) {
				t.Errorf("codex exec argv = %q, want %q", argv, want)
			}

			argv = buildAgentExecArgv("c", "codex", nil, nil, Options{Agent: "codex"})
			if want := []string{"exec", "-it", "c", codexBin}; !slices.Equal(argv, want) {
				t.Errorf("interactive codex argv = %q, want %q", argv, want)
			}

			argv = buildAgentExecArgv("c", "claude", nil, nil, Options{Agent: "claude", AgentArgs: []string{"-p", "p"}})
			if want := []string{"exec", "-i", "-e", "DISABLE_UPDATES=1", "c", claudeBin, "-p", "p"}; !slices.Equal(argv, want) {
				t.Errorf("claude print argv = %q, want %q", argv, want)
			}
		})
	}
}

// #2101: only a pipe or a regular file counts as input to forward. /dev/null,
// which the stream formatter gives its child, is a character device, and a stdin
// whose mode cannot be read counts as nothing.
func TestClassifyStdinTellsInputFromNullAndUnreadable(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	file, err := os.Create(filepath.Join(t.TempDir(), "input"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	closed, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		file *os.File
		want stdinKind
	}{
		{"dev null", null, stdinOther},
		{"pipe", pr, stdinData},
		{"regular file", file, stdinData},
		{"unreadable mode", closed, stdinOther},
	} {
		if got := classifyStdin(tc.file); got != tc.want {
			t.Errorf("classifyStdin(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// #1455: every other attach keeps the agent flags right after the binary: an
// interactive Codex prompt, and Claude even when its passthrough is print mode
// (the finite Claude ci-repair template) or happens to start with `exec`.
//
// #1604: a Claude print passthrough (`--print`/`-p` before any `--`) attaches
// with `-i`, because print-mode Claude never reads the TTY and the stream
// formatter's piped stdin is not one. #2101: a Codex `exec` passthrough picks its
// flags from the launcher's own stdin. Every other attach keeps `-it`.
func TestNonCodexExecPassthroughKeepsAgentFlagsAfterBinary(t *testing.T) {
	const prompt = "/cenci:ci-repair 42 PR #42 (b) has failing CI checks: lint."
	const claudeBin = "/opt/cenci-agent/current/node_modules/.bin/claude"
	const codexBin = "/opt/cenci-agent/current/node_modules/.bin/codex"
	for _, tc := range []struct {
		name, agent string
		shell       bool
		args, want  []string
	}{
		{"codex/interactive", "codex", false, []string{"$cenci:implement 42"}, []string{"exec", "-it", "c",
			codexBin,
			"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--model", "m", "$cenci:implement 42"}},
		{"codex/print-flag-stays-tty", "codex", false, []string{"--print", prompt}, []string{"exec", "-it", "c",
			codexBin,
			"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--model", "m", "--print", prompt}},
		{"codex/later-exec-word-stays-tty", "codex", false, []string{"resume", "exec"}, []string{"exec", "-it", "c",
			codexBin,
			"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--model", "m", "resume", "exec"}},
		{"codex/shell-with-exec-stays-tty", "codex", true, []string{"exec", prompt}, []string{"exec", "-it", "c", "/bin/bash"}},
		{"claude/interactive", "claude", false, []string{"/cenci:implement 42"}, []string{"exec", "-it", "-e", "DISABLE_UPDATES=1", "c",
			claudeBin,
			"--dangerously-skip-permissions", "--model", "m", "/cenci:implement 42"}},
		{"claude/print", "claude", false, []string{"--print", prompt}, []string{"exec", "-i", "-e", "DISABLE_UPDATES=1", "c",
			claudeBin,
			"--dangerously-skip-permissions", "--model", "m", "--print", prompt}},
		{"claude/print-short", "claude", false, []string{"-p", prompt}, []string{"exec", "-i", "-e", "DISABLE_UPDATES=1", "c",
			claudeBin,
			"--dangerously-skip-permissions", "--model", "m", "-p", prompt}},
		{"claude/print-with-stream-flags", "claude", false,
			[]string{"--print", "--output-format", "stream-json", "--verbose", prompt},
			[]string{"exec", "-i", "-e", "DISABLE_UPDATES=1", "c", claudeBin,
				"--dangerously-skip-permissions", "--model", "m", "--print", "--output-format", "stream-json", "--verbose", prompt}},
		{"claude/print-after-double-dash-stays-tty", "claude", false, []string{"--", "-p", prompt}, []string{"exec", "-it", "-e", "DISABLE_UPDATES=1", "c",
			claudeBin,
			"--dangerously-skip-permissions", "--model", "m", "--", "-p", prompt}},
		{"claude/long-print-after-double-dash-stays-tty", "claude", false, []string{"--resume", "--", "--print", prompt}, []string{"exec", "-it", "-e", "DISABLE_UPDATES=1", "c",
			claudeBin,
			"--dangerously-skip-permissions", "--model", "m", "--resume", "--", "--print", prompt}},
		{"claude/exec-word", "claude", false, []string{"exec", "x"}, []string{"exec", "-it", "-e", "DISABLE_UPDATES=1", "c",
			claudeBin,
			"--dangerously-skip-permissions", "--model", "m", "exec", "x"}},
		{"claude/shell-with-print-stays-tty", "claude", true, []string{"--print", prompt}, []string{"exec", "-it", "c", "/bin/bash"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv := buildAgentExecArgv("c", tc.agent, agentCmdArgsFor(launchCtx{Agent: tc.agent, Model: "m"}), nil,
				Options{Agent: tc.agent, AgentArgs: tc.args, Shell: tc.shell})
			if !slices.Equal(argv, tc.want) {
				t.Errorf("argv = %q, want %q", argv, tc.want)
			}
		})
	}
}

func TestAddDirAttachArgv_ShellForwardsNoToken(t *testing.T) {
	ctx := launchCtx{Agent: "claude", Model: "sonnet", AddDirs: addDirTestMounts}

	argv := buildAgentExecArgv("c", "claude", agentCmdArgsFor(ctx), nil, Options{Agent: "claude", Shell: true})

	if argv[len(argv)-1] != "/bin/bash" {
		t.Errorf("--shell attach must end in /bin/bash, got %q", argv)
	}
	for _, tok := range argv {
		if strings.HasPrefix(tok, "--add-dir") {
			t.Errorf("--shell has no agent process to receive %q; argv = %q", tok, argv)
		}
	}
}

func TestAddDirPassthroughFlag_IsForwardedVerbatimWithoutMountOrTranslation(t *testing.T) {
	ctx := launchCtx{Agent: "claude", Model: "sonnet"}
	opts := Options{Agent: "claude", AgentArgs: []string{"--add-dir", "/x"}}

	argv := buildAgentExecArgv("c", "claude", agentCmdArgsFor(ctx), nil, opts)

	if tail := argv[len(argv)-2:]; !slices.Equal(tail, []string{"--add-dir", "/x"}) {
		t.Errorf("passthrough tail = %q, want the user's own --add-dir /x verbatim", tail)
	}
	e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
	args, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, limitsTestScope(t), opts, t.TempDir(), false, false, DefaultSandboxPlugins(), nil, nil)
	if err != nil {
		t.Fatalf("assembleRunArgs: %v", err)
	}
	if got := reposVolumeValues(args); len(got) != 0 {
		t.Errorf("a passthrough --add-dir must not create a mount, got %q", got)
	}
}

// AC1 / Assumptions: @cenci-runtime is validated against the closed set
// docker/podman when written. Any other runtime tags nothing and injects no ID.
func TestTagLaunchPane_UnsupportedRuntimeTagsNothing(t *testing.T) {
	for _, agent := range launchTestAgents {
		t.Run(agent, func(t *testing.T) {
			inTmux(t)
			rec := installPaneOptionRecorder(t)
			e := &Engine{Runtime: "nerdctl", Stderr: &bytes.Buffer{}}
			container := agent + "-cenci-repo"

			tag := e.tagLaunchPane(container)

			if len(rec.Calls) != 0 {
				t.Errorf("pane options were set for an unsupported runtime: %+v", rec.Calls)
			}
			requireNoLaunchTriple(t, attachArgvWithTag(agent, container, tag), "unsupported runtime")
		})
	}
}

// -- ticket #1803: the Azure staging decision in create, reuse, reseed and the note --

// TestAssembleRunArgs_StampsTheAzureStagingLabel is the create half of P9: every
// container carries `cenci-sand.azure-staging=staged|none`, once, matching the
// staging decision the create argv was built from (assembleRunArgs' bool is the
// decision's Staged). The Azure binds are the other half of the same flag, each
// read-only.
func TestAssembleRunArgs_StampsTheAzureStagingLabel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		staged    bool
		wantLabel string
	}{
		{"staged", true, "staged"},
		{"not staged", false, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Engine{Runtime: "docker", Stderr: &bytes.Buffer{}}
			home := t.TempDir()
			writeAzureCreds(t, home)

			args, err := e.assembleRunArgs("claude", "/usr/local/bin/cenci", "/run/user/1000/cenci", true, limitsTestScope(t), Options{Agent: "claude"}, home, false, tc.staged, DefaultSandboxPlugins(), nil, nil)
			if err != nil {
				t.Fatalf("assembleRunArgs: %v", err)
			}

			requireStagingLabel(t, args, tc.wantLabel)
			labels := 0
			for _, a := range args {
				if strings.HasPrefix(a, "cenci-sand.azure-staging=") {
					labels++
				}
			}
			if labels != 1 {
				t.Errorf("the create argv carries %d cenci-sand.azure-staging labels, want exactly one:\n%s", labels, strings.Join(args, " "))
			}
			if tc.staged {
				requireAzureMounts(t, args, home)
				return
			}
			requireNoAzureMounts(t, args)
		})
	}
}

// runningAzureContainer scripts the fake runtime so the repository's scoped
// container is running and otherwise compatible (shared read-only agent mount, no
// host socket, dind off), created with the given cenci-sand.azure-staging label
// value and with mounts (one "<source>::<destination>" line each) on top of the
// workspace. It returns the container name.
func runningAzureContainer(t *testing.T, h azureHost, label string, mounts ...string) string {
	t.Helper()
	scope := ComputeScope("claude", "", h.repo, h.home)
	t.Setenv("FAKE_PS", scope.ContainerName+"\n")
	t.Setenv("FAKE_INSPECT_MOUNTS", AgentCLIVolumeName("claude")+"|/opt/cenci-agent|false\n")
	posture := "off|runc|0\nworkspace-vol::/workspace\n"
	for _, m := range mounts {
		posture += m + "\n"
	}
	t.Setenv("FAKE_REUSE_POSTURE", posture+"\n")
	t.Setenv("FAKE_AZURE_STAGING", label)
	return scope.ContainerName
}

// TestDryRun_Reuse_AzureStagingMustMatchTheCurrentDecision is the reuse half of
// P9 and the legacy rule of Q1, through the attach path shared by Launch and
// `cenci open --dry-run`. A running container is reused only when the staging it
// was created with equals the current decision; a mismatch is refused with a
// `cenci sandbox stop <container>` remedy, because mounts are fixed for a
// container's lifetime. A container created before the label existed counts as
// staged when any of its mounts sits under the Azure staging directory and as
// none otherwise; a label that is neither staged nor none is refused.
func TestDryRun_Reuse_AzureStagingMustMatchTheCurrentDecision(t *testing.T) {
	supported := azureLabels("present", azureTestBaseTag)
	noGrant := azureScenario{request: true, repoImage: true, labels: supported}
	notRequested := azureScenario{}
	azureMount := "/home/dev-host/.azure/azureProfile.json::" + azureCredsStageDir + "/azureProfile.json"

	for _, tc := range []struct {
		name        string
		scenario    azureScenario // the current decision: azureStageable stages, the others do not
		label       string
		mounts      []string
		wantRefused bool
	}{
		{"none container, decision none", noGrant, "none", nil, false},
		{"none container, decision not requested", notRequested, "none", nil, false},
		{"staged container, decision none", noGrant, "staged", []string{azureMount}, true},
		{"staged container, decision not requested", notRequested, "staged", []string{azureMount}, true},
		{"staged container, decision staged", azureStageable, "staged", []string{azureMount}, false},
		{"none container, decision staged", azureStageable, "none", nil, true},
		{"unknown label, decision none", noGrant, "maybe", nil, true},
		{"unknown label, decision staged", azureStageable, "maybe", nil, true},
		{"capitalized label", noGrant, "None", nil, true},
		{"no label with an Azure mount counts as staged, decision none", noGrant, "", []string{azureMount}, true},
		{"no label with an Azure mount counts as staged, decision staged", azureStageable, "", []string{azureMount}, false},
		{"no label and no Azure mount counts as none, decision none", noGrant, "", nil, false},
		{"no label and no Azure mount counts as none, decision staged", azureStageable, "", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAzureHost(t)
			h.apply(t, tc.scenario)
			container := runningAzureContainer(t, h, tc.label, tc.mounts...)

			plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
			if !tc.wantRefused {
				if err != nil {
					t.Fatalf("reuse was refused: %v", err)
				}
				if plan.Mode != "attach" || plan.CreateArgv != nil {
					t.Errorf("plan = mode %q with create argv %q, want a plain attach", plan.Mode, plan.CreateArgv)
				}
				return
			}
			if err == nil {
				t.Fatalf("reuse of the running container was accepted (mode %q), want a refusal", plan.Mode)
			}
			if want := "cenci sandbox stop " + container; !strings.Contains(err.Error(), want) {
				t.Errorf("refusal %q does not name the remedy %q", err, want)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "azure") {
				t.Errorf("refusal %q does not say it is about Azure staging", err)
			}
		})
	}
}

// TestDryRun_Reuse_AzureStagingLabelReadFailure_IsRefused pins fail-closed reuse:
// when the label cannot be read, the container is not reused on a guess.
func TestDryRun_Reuse_AzureStagingLabelReadFailure_IsRefused(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureScenario{})
	runningAzureContainer(t, h, "none")
	t.Setenv("FAKE_AZURE_STAGING_EXIT", "1")

	if plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"}); err == nil {
		t.Fatalf("an unreadable staging label was accepted (mode %q), want an error", plan.Mode)
	}
}

// TestDryRun_ReseedCreds_AzureStagingFollowsTheCurrentDecision is P10. An
// explicit reseed adds CENCI_SANDBOX_RESEED_CREDS=1, and the Azure staging mounts
// only while the decision is staged: after the grant is withdrawn, or the
// repository is denied, the reseed create argv carries none.
func TestDryRun_ReseedCreds_AzureStagingFollowsTheCurrentDecision(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureStageable)
	opts := Options{Agent: "claude", ReseedCreds: true}

	plan, err := azureDryRunEngine().DryRun(opts)
	if err != nil {
		t.Fatalf("DryRun (granted): %v", err)
	}
	if !containsSubsequence(plan.CreateArgv, []string{"-e", "CENCI_SANDBOX_RESEED_CREDS=1"}) {
		t.Fatalf("the reseed env is missing from the create argv:\n%s", strings.Join(plan.CreateArgv, " "))
	}
	requireAzureMounts(t, plan.CreateArgv, h.home)
	requireStagingLabel(t, plan.CreateArgv, "staged")

	h.writeGrant(t, nil, nil)
	plan, err = azureDryRunEngine().DryRun(opts)
	if err != nil {
		t.Fatalf("DryRun (grant withdrawn): %v", err)
	}
	if !containsSubsequence(plan.CreateArgv, []string{"-e", "CENCI_SANDBOX_RESEED_CREDS=1"}) {
		t.Errorf("the reseed env is missing after the grant was withdrawn:\n%s", strings.Join(plan.CreateArgv, " "))
	}
	requireNoAzureMounts(t, plan.CreateArgv)
	requireStagingLabel(t, plan.CreateArgv, "none")
	requireDecision(t, "reseed after withdrawal", plan.Posture.AzureCredentials, false, "no-grant")

	h.writeGrant(t, []string{h.repo}, []string{h.repo})
	plan, err = azureDryRunEngine().DryRun(opts)
	if err != nil {
		t.Fatalf("DryRun (denied): %v", err)
	}
	requireNoAzureMounts(t, plan.CreateArgv)
	requireDecision(t, "reseed while denied", plan.Posture.AzureCredentials, false, "denied")
}

// TestWarnAzureNotStaged_PrintsOneLineNamingTheReasonAndItsRemedy is P11: when the
// repository requested Azure and the decision is not staged for any reason other
// than denied, `cenci open` prints exactly one stderr line that names the reason
// and the remedy, never a multi-line block.
func TestWarnAzureNotStaged_PrintsOneLineNamingTheReasonAndItsRemedy(t *testing.T) {
	for _, reason := range []string{"no-grant", "capability-unsupported", "capability-unverifiable", "capability-stale"} {
		t.Run(reason, func(t *testing.T) {
			var stderr bytes.Buffer
			e := &Engine{Stderr: &stderr}
			remedy := "REMEDY-" + reason + " run this"

			e.warnAzureNotStaged(launchCtx{Azure: AzureDecision{Reason: reason, Remedy: remedy}})

			out := stderr.String()
			if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
				t.Fatalf("the note is not exactly one line: %q", out)
			}
			for _, want := range []string{reason, remedy} {
				if !strings.Contains(out, want) {
					t.Errorf("the note %q does not name %q", out, want)
				}
			}
		})
	}
}

// TestWarnAzureNotStaged_IsSilentWhenThereIsNothingToSay is the other half of
// P11: a denied repository prints nothing, so a tool-only repository can opt out
// of the note; not-requested and staged have nothing to report either.
func TestWarnAzureNotStaged_IsSilentWhenThereIsNothingToSay(t *testing.T) {
	// Control: the same call does print for a reason that has something to say,
	// so the silence below is a decision and not a helper that never writes.
	var control bytes.Buffer
	(&Engine{Stderr: &control}).warnAzureNotStaged(launchCtx{Azure: AzureDecision{Reason: "no-grant", Remedy: "add it to sandboxAzure.repositories"}})
	if control.Len() == 0 {
		t.Fatal("the note printed nothing for no-grant, so the silence assertions below would be vacuous")
	}

	for _, tc := range []struct {
		name     string
		decision AzureDecision
	}{
		{"denied", AzureDecision{Reason: "denied", Remedy: "remove it from sandboxAzure.deniedRepositories"}},
		{"not requested", AzureDecision{Reason: "not-requested", Remedy: "set sandbox.azure"}},
		{"staged", AzureDecision{Staged: true, Reason: "staged"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			e := &Engine{Stderr: &stderr}

			e.warnAzureNotStaged(launchCtx{Azure: tc.decision})

			if out := stderr.String(); out != "" {
				t.Errorf("the note printed %q for %s, want nothing", out, tc.name)
			}
		})
	}
}

// keptCopiesMarkerContent is the marker content the fake runtime is told to
// hold. The marker is container-writable, so the launcher probes its presence
// only (`test -f`): it never reads the content, and the fake never emits it.
const keptCopiesMarkerContent = "MARKER-CONTENT-SENTINEL-1804"

// keptCopiesEngine returns an Engine over a fake docker whose argv log is
// returned, with stderr captured. The marker answer is scripted through
// FAKE_AZURE_SEEDED_MARKER[_EXIT|_SLEEP|_SIGNAL].
func keptCopiesEngine(t *testing.T) (e *Engine, stderr *bytes.Buffer, callLog string) {
	t.Helper()
	fakeDir := t.TempDir()
	callLog = filepath.Join(fakeDir, "calls.txt")
	writeFakeRuntime(t, fakeDir, "docker", callLog)
	stderr = &bytes.Buffer{}
	return &Engine{Runtime: filepath.Join(fakeDir, "docker"), Stderr: stderr}, stderr, callLog
}

var keptCopiesScope = Scope{VolumeName: "claude-cenci-home-test", Image: "cenci-sandbox:test"}

// markerReads counts the home-volume probes of the seeded marker in the call
// log: one `run ... --entrypoint /usr/bin/test ... -f <marker>` per probe.
func markerReads(t *testing.T, callLog string) int {
	t.Helper()
	return len(markerCallLines(t, callLog, azureSeededMarkerPath))
}

// markerCallLines returns every runtime call in the log that names the marker
// path, whatever its shape, so a test can see how the marker was touched.
func markerCallLines(t *testing.T, callLog, marker string) []string {
	t.Helper()
	raw, err := os.ReadFile(callLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, marker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireStatusOnlyProbe asserts the observable contract that the launcher
// never reads the marker's content: every call that names the marker runs
// `test -f` as the entrypoint (false for a device, FIFO or directory, and it
// never opens the file), and none runs `cat`.
func requireStatusOnlyProbe(t *testing.T, callLog string, wantCalls int) {
	t.Helper()
	lines := markerCallLines(t, callLog, azureSeededMarkerPath)
	if len(lines) != wantCalls {
		t.Fatalf("%d runtime calls name the marker, want %d:\n%s", len(lines), wantCalls, strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		if !strings.Contains(line, "--entrypoint /usr/bin/test ") || !strings.HasSuffix(line, " -f "+azureSeededMarkerPath) {
			t.Errorf("the marker call %q is not a `test -f` probe", line)
		}
		if strings.Contains(line, "/bin/cat") {
			t.Errorf("the marker call %q reads content through cat", line)
		}
	}
}

// shortenAzureMarkerProbeTimeout lets a test see the probe's bound without
// waiting out the production value.
func shortenAzureMarkerProbeTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := azureMarkerProbeTimeout
	azureMarkerProbeTimeout = d
	t.Cleanup(func() { azureMarkerProbeTimeout = old })
}

// TestWarnAzureKeptCopies_NotStagedWithMarker_WarnsOnceNamingTheRecovery is P15
// at the helper: whatever the reason the decision is not staged (a withdrawn
// grant, a denial, a repository that no longer requests Azure, an image without
// the CLI), a present marker prints exactly one Warning line that says host
// Azure copies were kept in the home volume, that the grant may have been for
// another repository with the same directory name, and names both recoveries and
// `--name`, and never prints the container-written marker content.
func TestWarnAzureKeptCopies_NotStagedWithMarker_WarnsOnceNamingTheRecovery(t *testing.T) {
	for _, reason := range []string{"not-requested", "denied", "no-grant", "capability-unsupported", "capability-unverifiable", "capability-stale"} {
		t.Run(reason, func(t *testing.T) {
			e, stderr, callLog := keptCopiesEngine(t)
			t.Setenv("FAKE_AZURE_SEEDED_MARKER", keptCopiesMarkerContent)

			e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: reason}})

			out := stderr.String()
			if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") || !strings.HasPrefix(out, "Warning:") {
				t.Fatalf("the warning is not exactly one Warning: line: %q", out)
			}
			for _, want := range []string{
				"host Azure copies",
				"were kept in the home volume",
				"the grant may have been for another repository with the same directory name",
				"`az logout`",
				"~/.azure/.cenci-host-seeded",
				"`cenci sandbox prune --volumes`",
				"`cenci open --name <name>`",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("the warning %q does not name %q", out, want)
				}
			}
			// The marker is removed AFTER az logout empties the auth files.
			if logout, remove := strings.Index(out, "az logout"), strings.Index(out, "~/.azure/.cenci-host-seeded"); logout < 0 || remove < logout {
				t.Errorf("the warning does not put the marker removal after az logout: %q", out)
			}
			if strings.Contains(out, keptCopiesMarkerContent) {
				t.Errorf("the warning prints the container-written marker content: %q", out)
			}
			requireStatusOnlyProbe(t, callLog, 1)
		})
	}
}

// TestWarnAzureKeptCopies_StagedLaunch_NeverReadsTheMarker is the other half of
// P15: a staged launch prints no such warning and does not even read the marker.
func TestWarnAzureKeptCopies_StagedLaunch_NeverReadsTheMarker(t *testing.T) {
	// Control: the same engine and marker warn for a non-staged decision, so the
	// silence below is a decision and not a fake that never answers.
	ce, cstderr, ccallLog := keptCopiesEngine(t)
	t.Setenv("FAKE_AZURE_SEEDED_MARKER", keptCopiesMarkerContent)
	ce.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: "no-grant"}})
	if cstderr.Len() == 0 || markerReads(t, ccallLog) != 1 {
		t.Fatalf("the control printed %q after %d reads, so the staged assertions would be vacuous", cstderr.String(), markerReads(t, ccallLog))
	}

	e, stderr, callLog := keptCopiesEngine(t)
	e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Staged: true, Reason: "staged"}})

	if out := stderr.String(); out != "" {
		t.Errorf("a staged launch printed %q, want nothing", out)
	}
	if n := markerReads(t, callLog); n != 0 {
		t.Errorf("a staged launch read the marker %d times, want 0", n)
	}
}

// TestWarnAzureKeptCopies_AbsentMarker_PrintsNothing pins that a legitimately
// absent marker (`test -f` exits 1, or the fake holds no marker at all) is
// silent, after a real probe happened.
func TestWarnAzureKeptCopies_AbsentMarker_PrintsNothing(t *testing.T) {
	for _, tc := range []struct{ name, exit string }{
		{"test -f exits 1", "1"},
		{"no marker held", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, stderr, callLog := keptCopiesEngine(t)
			if tc.exit != "" {
				t.Setenv("FAKE_AZURE_SEEDED_MARKER_EXIT", tc.exit)
			}

			e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: "not-requested"}})

			if out := stderr.String(); out != "" {
				t.Errorf("an absent marker printed %q, want nothing", out)
			}
			requireStatusOnlyProbe(t, callLog, 1)
		})
	}
}

// requireDistinctFailedReadWarning asserts out is exactly the one failed-read
// Warning line, in wording distinct from the kept-copies warning, with nothing
// else beside it (a probe that failed prints no line of its own).
func requireDistinctFailedReadWarning(t *testing.T, out string) {
	t.Helper()
	if strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "Warning:") {
		t.Fatalf("the read-failure warning is not exactly one Warning: line: %q", out)
	}
	if !strings.Contains(out, "could not read the Azure seeded-copies marker") || !strings.Contains(out, "unknown") {
		t.Errorf("the warning %q does not say the read failed and the state is unknown", out)
	}
	for _, notWant := range []string{"were kept in the home volume", "`az logout`", "prune --volumes", keptCopiesMarkerContent} {
		if strings.Contains(out, notWant) {
			t.Errorf("the read-failure warning %q carries %q from the kept-copies wording", out, notWant)
		}
	}
}

// TestWarnAzureKeptCopies_FailedRead_PrintsADistinctWarning is P23: any outcome
// that is not a clean `test -f` answer (the runtime rejected or could not run
// the request, exit 125/126/127; a kill-style exit 137; any other unexpected exit
// code) says the launcher could not look, in wording distinct from the
// kept-copies warning, and never collapses that into "absent" (#1163). It
// returns normally, which is what lets the launch go on to attach (the
// black-box open test asserts the attach).
func TestWarnAzureKeptCopies_FailedRead_PrintsADistinctWarning(t *testing.T) {
	for _, exit := range []string{"2", "125", "126", "127", "137"} {
		t.Run("exit "+exit, func(t *testing.T) {
			e, stderr, callLog := keptCopiesEngine(t)
			t.Setenv("FAKE_AZURE_SEEDED_MARKER", keptCopiesMarkerContent)
			t.Setenv("FAKE_AZURE_SEEDED_MARKER_EXIT", exit)

			e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: "no-grant"}})

			requireDistinctFailedReadWarning(t, stderr.String())
			requireStatusOnlyProbe(t, callLog, 1)
		})
	}
}

// TestWarnAzureKeptCopies_ProbeKilledBySignal_PrintsADistinctWarning: a probe
// whose runtime died of a signal has no exit code at all; it is "could not
// look", never "absent".
func TestWarnAzureKeptCopies_ProbeKilledBySignal_PrintsADistinctWarning(t *testing.T) {
	e, stderr, _ := keptCopiesEngine(t)
	t.Setenv("FAKE_AZURE_SEEDED_MARKER_SIGNAL", "KILL")

	e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: "no-grant"}})

	requireDistinctFailedReadWarning(t, stderr.String())
}

// TestWarnAzureKeptCopies_RuntimeCannotBeRun_PrintsOnlyTheDistinctWarning: when
// the runtime binary itself cannot be started the launcher prints the one
// failed-read line and nothing else, so the "exactly one line" contract holds
// for every way the probe can fail.
func TestWarnAzureKeptCopies_RuntimeCannotBeRun_PrintsOnlyTheDistinctWarning(t *testing.T) {
	var stderr bytes.Buffer
	e := &Engine{Runtime: filepath.Join(t.TempDir(), "no-such-runtime"), Stderr: &stderr}

	e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: "no-grant"}})

	requireDistinctFailedReadWarning(t, stderr.String())
}

// TestWarnAzureKeptCopies_HungProbe_TimesOutWarnsAndReturns pins the bound: the
// marker path is container-controlled (a FIFO or a symlink to a device would
// block or stream forever under a read), so a probe that never answers is cut
// off at azureMarkerProbeTimeout, reported as "could not look", and the launch
// goes on rather than hanging every later `cenci open` for the scope.
func TestWarnAzureKeptCopies_HungProbe_TimesOutWarnsAndReturns(t *testing.T) {
	shortenAzureMarkerProbeTimeout(t, 200*time.Millisecond)
	e, stderr, callLog := keptCopiesEngine(t)
	t.Setenv("FAKE_AZURE_SEEDED_MARKER", keptCopiesMarkerContent)
	t.Setenv("FAKE_AZURE_SEEDED_MARKER_SLEEP", "30")

	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		e.warnAzureKeptCopies(launchCtx{Scope: keptCopiesScope, Azure: AzureDecision{Reason: "no-grant"}})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("warnAzureKeptCopies did not return for a hung probe")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the hung probe held the launch for %s, want about the shortened timeout", elapsed)
	}

	requireDistinctFailedReadWarning(t, stderr.String())
	requireStatusOnlyProbe(t, callLog, 1)
}
