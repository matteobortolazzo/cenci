package main_test

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
)

// -- cenci audit (ticket #588) ---------------------------------------------
//
// `cenci audit [flags]` is a read-only report on the effective sandbox
// security posture the launcher WOULD apply for the current repo/agent/
// flags — see internal/sandbox/launcher/audit.go. These black-box tests
// drive the real built `cenci` binary as a subprocess, mirroring
// diagnose_cmd_test.go/diagnose_test.go's pattern (same package, shared
// binaryPath built once in TestMain in main_test.go).
//
// NOTE (red phase): main.go does not yet route the "audit" verb to
// runAudit (that wiring lands in a later, non-red phase per the ticket's
// Files to Modify list) — every test below currently observes the generic
// "cenci: unknown subcommand \"audit\"" fallback instead of real audit
// behavior, which is the intended red-phase failure.

// auditRepoDir git-inits a temp dir (skipping the test if git isn't
// available) and returns its path, for the tests that need repo scope.
func auditRepoDir(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Skipf("git init unavailable: %v\n%s", err, out)
	}
	return repo
}

// Every test below uses auditSecurityEnv (audit_security_faketest_test.go)
// for its subprocess environment: an isolated HOME and a fresh
// CENCI_SOCKET_DIR with no live daemon socket — audit must never start one
// (it probes read-only, unlike Launch's resolveCenciWiring) — plus PATH
// pinned to a fake docker/podman (writeAuditFakeRuntimes) whose FAKE_PS
// defaults to empty (no running container). Ticket #627's
// NewForAuditWithRuntime resolves a real runtime via
// internal/sandbox.ContainerRuntime(), so every pre-existing hermetic test in
// this file must pin PATH the same way — otherwise a host with a real
// docker/podman installed (daemon up or down) could perturb these
// exact-output assertions (watch/docs/test-strategy.md #620).
func TestAudit_TextOutput_ReportsAgentAndSections(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit: %v\n%s", err, output)
	}
	out := string(output)
	if !strings.Contains(out, "claude") {
		t.Errorf("expected the audited agent \"claude\" reported in the text output, got:\n%s", out)
	}
	if !strings.Contains(out, "Boundary weakenings") {
		t.Errorf("expected a clearly demarcated \"Boundary weakenings\" section, got:\n%s", out)
	}
	if !strings.Contains(out, "Nested Docker") {
		t.Errorf("expected a separate \"Nested Docker (sysbox-isolated)\" section, got:\n%s", out)
	}
}

func TestAudit_JSONOutput_ParsesWithExpectedFields(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed map[string]any
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}
	for _, key := range []string{
		"agent", "scope", "image", "workspace", "network", "dind",
		"mounts", "volumes", "env", "forwardedEnv", "credentialSources",
		"boundaryWeakenings", "azureCredentials", "reseedCreds",
	} {
		if _, ok := parsed[key]; !ok {
			t.Errorf("cenci audit --json output missing field %q; got:\n%s", key, output)
		}
	}
}

// TestAudit_JSONOutput_HasProbeApplicableStagedFields covers the new #598
// credentialSources fields at the command level: every credentialSources
// entry must carry "probe"/"applicable"/"staged" keys alongside the
// existing "present".
func TestAudit_JSONOutput_HasProbeApplicableStagedFields(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}
	out := string(output)

	for _, key := range []string{`"probe"`, `"applicable"`, `"staged"`} {
		if !strings.Contains(out, key) {
			t.Errorf("cenci audit --json output missing expected credentialSources field %s; got:\n%s", key, out)
		}
	}

	var parsed struct {
		CredentialSources []struct {
			Type       string `json:"type"`
			Present    bool   `json:"present"`
			Probe      string `json:"probe"`
			Applicable bool   `json:"applicable"`
			Staged     bool   `json:"staged"`
		} `json:"credentialSources"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}
	if len(parsed.CredentialSources) == 0 {
		t.Fatalf("expected at least one credentialSources entry, got none; output:\n%s", output)
	}
	for _, src := range parsed.CredentialSources {
		if src.Probe == "" {
			t.Errorf("credentialSources[%s].probe is empty, want a non-empty probe state", src.Type)
		}
	}
}

// -- ticket #737: cenci audit --add-dir --------------------------------------

// addDirAuditTarget makes a fresh resolved directory outside the repo and HOME.
func addDirAuditTarget(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

type auditAddDirEntry struct {
	Option        string `json:"option"`
	Active        bool   `json:"active"`
	Effect        string `json:"effect"`
	HostPath      string `json:"hostPath"`
	ContainerPath string `json:"containerPath"`
}

// TestAuditAddDir_PlannedPosture_TextAndJSONCarryOptionHostAndContainerPath
// covers the planned-posture AC at the command level: each --add-dir is one
// boundary weakening with option "--add-dir", hostPath and containerPath.
func TestAuditAddDir_PlannedPosture_TextAndJSONCarryOptionHostAndContainerPath(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	a, b := addDirAuditTarget(t, "notes-repo"), addDirAuditTarget(t, "Shared Lib")
	env := auditSecurityEnv(t, home, t.TempDir())

	jsonCmd := exec.Command(binaryPath, "audit", "--json", "--add-dir", a, "--add-dir", b)
	jsonCmd.Env = env
	jsonCmd.Dir = repo
	output, err := jsonCmd.Output()
	if err != nil {
		t.Fatalf("cenci audit --json --add-dir: %v\n%s", err, output)
	}
	var parsed struct {
		Basis              string             `json:"basis"`
		BoundaryWeakenings []auditAddDirEntry `json:"boundaryWeakenings"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, output)
	}
	want := []auditAddDirEntry{
		{Option: "--add-dir", Active: true, HostPath: a, ContainerPath: "/repos/notes-repo"},
		{Option: "--add-dir", Active: true, HostPath: b, ContainerPath: "/repos/shared-lib"},
	}
	if len(parsed.BoundaryWeakenings) != len(want) {
		t.Fatalf("boundaryWeakenings = %+v, want one entry per added dir\n%s", parsed.BoundaryWeakenings, output)
	}
	for i, got := range parsed.BoundaryWeakenings {
		if got.Option != want[i].Option || !got.Active || got.HostPath != want[i].HostPath || got.ContainerPath != want[i].ContainerPath || got.Effect == "" {
			t.Errorf("boundaryWeakenings[%d] = %+v, want %+v with an effect", i, got, want[i])
		}
	}

	textCmd := exec.Command(binaryPath, "audit", "--add-dir", a)
	textCmd.Env = env
	textCmd.Dir = repo
	text, err := textCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --add-dir: %v\n%s", err, text)
	}
	if line := "--add-dir active=true: " + a + " -> /repos/notes-repo: "; !strings.Contains(string(text), line) {
		t.Errorf("text output missing %q:\n%s", line, text)
	}
}

func TestAuditAddDir_RejectedPath_Exits2WithOneLineHint(t *testing.T) {
	repo := auditRepoDir(t)
	cmd := exec.Command(binaryPath, "audit", "--add-dir", repo)
	cmd.Env = auditSecurityEnv(t, t.TempDir(), t.TempDir())
	cmd.Dir = repo
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()

	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 2 {
		t.Fatalf("exit = %v, want 2\nstderr: %s", err, stderr.String())
	}
	line := strings.TrimRight(stderr.String(), "\n")
	if strings.Contains(line, "\n") || !strings.Contains(line, "overlaps the primary workspace") {
		t.Errorf("stderr = %q, want one overlap hint line", stderr.String())
	}
}

// TestAuditAddDir_RunningContainer_ReportsItsReposMountsWithBasisRunning covers
// the observed-posture AC: no --add-dir flag is needed, the entries come from
// the running container's own /repos/ mounts.
func TestAuditAddDir_RunningContainer_ReportsItsReposMountsWithBasisRunning(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	scope := launcher.ComputeScope("claude", "", repo, home)
	cmd, _ := auditFakeRuntimeCmd(t, repo, home, "audit", "--json")
	cmd.Env = append(cmd.Env,
		"FAKE_PS="+scope.ContainerName+"\n",
		"FAKE_OBSERVED_POSTURE=cenci-sandbox:latest|bridge|runc||0\n"+repo+"::/workspace::true\n/srv/alpha::/repos/alpha::true\n\n",
	)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed struct {
		Basis              string             `json:"basis"`
		BoundaryWeakenings []auditAddDirEntry `json:"boundaryWeakenings"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, output)
	}
	if parsed.Basis != "running" {
		t.Errorf(`"basis" = %q, want "running"`, parsed.Basis)
	}
	if len(parsed.BoundaryWeakenings) != 1 || parsed.BoundaryWeakenings[0].Option != "--add-dir" ||
		parsed.BoundaryWeakenings[0].HostPath != "/srv/alpha" || parsed.BoundaryWeakenings[0].ContainerPath != "/repos/alpha" {
		t.Errorf("boundaryWeakenings = %+v, want the one observed --add-dir /srv/alpha -> /repos/alpha", parsed.BoundaryWeakenings)
	}
}

// TestAudit_JSONOutput_KeyShapePinned pins the `cenci audit --json` key shape
// for `--agent claude` (#1201 AC: "no change to the audit --json field shape"):
// the top-level key set and the key set of every `env` and `forwardedEnv`
// entry are asserted as explicit expected lists, so a refactor of how the
// secret-name set is resolved cannot silently add, drop or rename a key.
// CONTEXT7_API_KEY is set so forwardedEnv carries a secret entry whose key set
// is checked alongside the non-secret ones.
func TestAudit_JSONOutput_KeyShapePinned(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = append(auditSecurityEnv(t, home, t.TempDir()), "CONTEXT7_API_KEY=sentinel-keyshape-1201")
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed map[string]any
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}

	wantTop := []string{
		"agent", "azureCredentials", "basis", "boundaryWeakenings", "credentialSources", "dind",
		"env", "forwardedEnv", "image", "mounts", "network", "repoRoot",
		"reseedCreds", "scope", "volumes", "workspace",
	}
	if got := slices.Sorted(maps.Keys(parsed)); !slices.Equal(got, wantTop) {
		t.Errorf("top-level keys = %v, want %v", got, wantTop)
	}

	wantEntry := []string{"name", "secret"}
	for _, field := range []string{"env", "forwardedEnv"} {
		entries, ok := parsed[field].([]any)
		if !ok || len(entries) == 0 {
			t.Fatalf("%s = %v, want a non-empty array", field, parsed[field])
		}
		for i, e := range entries {
			obj, ok := e.(map[string]any)
			if !ok {
				t.Fatalf("%s[%d] = %v, want an object", field, i, e)
			}
			if got := slices.Sorted(maps.Keys(obj)); !slices.Equal(got, wantEntry) {
				t.Errorf("%s[%d] keys = %v, want %v", field, i, got, wantEntry)
			}
		}
	}
}

// TestAudit_JSONOutput_EnvSecretFlagsContextKeyTrue covers the secret
// classification of CONTEXT7_API_KEY in the audit JSON (#598, reshaped by
// #1201): the key is no longer forwarded at container creation, so it is
// ABSENT from the create-time "env" list; it is forwarded per exec, so it is
// PRESENT in "forwardedEnv" with "secret":true; and its VALUE must never
// appear anywhere in the JSON output.
func TestAudit_JSONOutput_EnvSecretFlagsContextKeyTrue(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	const contextSecret = "sentinel-secret-value-cmdjson1"
	t.Setenv("CONTEXT7_API_KEY", contextSecret)

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	type envEntry struct {
		Name   string `json:"name"`
		Secret bool   `json:"secret"`
	}
	var parsed struct {
		Env          []envEntry `json:"env"`
		ForwardedEnv []envEntry `json:"forwardedEnv"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}

	for _, e := range parsed.Env {
		if e.Name == "CONTEXT7_API_KEY" {
			t.Errorf("env must not carry CONTEXT7_API_KEY (no create-time forward, #1201), got %+v", parsed.Env)
		}
	}
	var forwarded *envEntry
	for i := range parsed.ForwardedEnv {
		if parsed.ForwardedEnv[i].Name == "CONTEXT7_API_KEY" {
			forwarded = &parsed.ForwardedEnv[i]
		}
	}
	if forwarded == nil {
		t.Fatalf("expected CONTEXT7_API_KEY in forwardedEnv, got %+v", parsed.ForwardedEnv)
	}
	if !forwarded.Secret {
		t.Errorf("forwardedEnv CONTEXT7_API_KEY secret = false, want true")
	}
	if strings.Contains(string(output), contextSecret) {
		t.Errorf("cenci audit --json leaked the CONTEXT7_API_KEY sentinel value:\n%s", output)
	}
}

// TestAudit_JSONOutput_CrossAgentCredential_PresentNotApplicableNotStaged is
// the command-level cross-agent scenario from the #598 plan: a claude audit
// with codex auth present on the host must report codex as present:true but
// applicable:false and staged:false.
func TestAudit_JSONOutput_CrossAgentCredential_PresentNotApplicableNotStaged(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"token":"sentinel"}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed struct {
		CredentialSources []struct {
			Type       string `json:"type"`
			Present    bool   `json:"present"`
			Probe      string `json:"probe"`
			Applicable bool   `json:"applicable"`
			Staged     bool   `json:"staged"`
		} `json:"credentialSources"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}

	var codex *struct {
		Type       string `json:"type"`
		Present    bool   `json:"present"`
		Probe      string `json:"probe"`
		Applicable bool   `json:"applicable"`
		Staged     bool   `json:"staged"`
	}
	for i := range parsed.CredentialSources {
		if parsed.CredentialSources[i].Type == "codex" {
			codex = &parsed.CredentialSources[i]
		}
	}
	if codex == nil {
		t.Fatalf("expected a codex credentialSources entry, got %+v", parsed.CredentialSources)
	}
	// Probe must be non-empty (e.g. "present") -- this is what forces the
	// present/applicable/staged assertions below to actually exercise the new
	// schema instead of vacuously passing on the current schema's zero-value
	// defaults for fields that don't exist yet.
	if codex.Probe == "" {
		t.Errorf("codex credentialSources.probe is empty, want a non-empty probe state (e.g. %q)", "present")
	}
	if !codex.Present {
		t.Errorf("codex credentialSources.present = false, want true (auth.json exists on host)")
	}
	if codex.Applicable {
		t.Errorf("codex credentialSources.applicable = true for a claude audit, want false")
	}
	if codex.Staged {
		t.Errorf("codex credentialSources.staged = true for a claude audit, want false (not applicable)")
	}
}

func TestAudit_UsageErrors_Exit2(t *testing.T) {
	tests := []struct {
		name string
		args []string
		dir  func(t *testing.T) string
	}{
		{
			name: "--dind and --no-dind together",
			args: []string{"audit", "--dind", "--no-dind"},
			dir:  auditRepoDir,
		},
		{
			name: "--dind outside repo scope",
			args: []string{"audit", "--dind"},
			dir:  func(t *testing.T) string { return t.TempDir() }, // not a git repo -> legacy scope
		},
		{
			name: "unknown flag",
			args: []string{"audit", "--bogus"},
			dir:  func(t *testing.T) string { return t.TempDir() },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			dir := tc.dir(t)

			cmd := exec.Command(binaryPath, tc.args...)
			cmd.Env = auditSecurityEnv(t, home, t.TempDir())
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			exitErr, ok := err.(*exec.ExitError)
			if !ok || exitErr.ExitCode() != 2 {
				t.Fatalf("expected a usage error exit 2, got %T %v\n%s", err, err, output)
			}
			// Distinguishes a real "cenci audit:"-prefixed usage error from
			// the generic "cenci: unknown subcommand" fallback main.go
			// prints for an unrecognized top-level verb — both happen to
			// exit 2, so the exit code alone can't tell them apart (mirrors
			// diagnose_test.go's TestDiagnose_UsageErrors_Exit2 precedent).
			if !strings.Contains(string(output), "cenci audit:") {
				t.Errorf("expected a \"cenci audit:\"-prefixed usage error, not the generic unknown-subcommand fallback, got:\n%s", output)
			}
		})
	}
}

// TestAudit_MalformedDindConfig_Exits1 mirrors the real-launch and dry-run
// #632 hard-fail (open_test.go's TestOpen_MalformedDindConfig_Exits1
// and open_dryrun_test.go's TestOpenDryRun_MalformedDindConfig_Exits1) for
// `cenci audit`: per Q2, audit hard-fails on malformed stored config exactly
// like launch/dry-run, rather than degrading it to a warning finding.
func TestAudit_MalformedDindConfig_Exits1(t *testing.T) {
	repoRoot := malformedDindRepoEnv(t)
	home := t.TempDir()

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("expected malformed .cenci/config.json to exit 1 (hard fail, not a usage error), got %T %v\n%s", err, err, output)
	}
	if !strings.Contains(string(output), "config.json") {
		t.Errorf("expected a path-bearing error naming config.json, got:\n%s", output)
	}
}

// TestAuditNoDind_SucceedsDespiteMalformedConfig pinned --no-dind as a
// config-free escape hatch for `cenci audit` too pre-#1002 (#632). #1002
// narrows it the same way as the launch/dry-run cases: Audit now ALSO
// resolves sandbox.plugins unconditionally after resolveDindForHost, so the
// same corrupt config.json --no-dind used to route around now hard-fails the
// plugins read instead.
func TestAuditNoDind_SucceedsDespiteMalformedConfig(t *testing.T) {
	repoRoot := malformedDindRepoEnv(t)
	home := t.TempDir()

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--no-dind")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("expected audit --no-dind with a malformed .cenci/config.json to exit 1 (the plugins read still hard-fails on it, #1002), got %T %v\n%s", err, err, output)
	}
	if !strings.Contains(string(output), "config.json") {
		t.Errorf("expected a path-bearing error naming config.json, got:\n%s", output)
	}
}

// TestAudit_MalformedSandboxPluginsConfig_Exits1 pins RepoSandboxPlugins'
// #632-mirroring hard-fail reaching `cenci audit`: a well-formed JSON
// document whose "sandbox.plugins" value is outside the closed set must
// hard-fail (exit 1) with a path-bearing, non-usage error naming the
// offending value, exactly like the dind-config hard-fail above.
func TestAudit_MalformedSandboxPluginsConfig_Exits1(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".cenci"), 0o755); err != nil {
		t.Fatalf("MkdirAll .cenci: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".cenci", "config.json"), []byte(`{"sandbox":{"plugins":["cenci","bogus-plugin"]}}`), 0o644); err != nil {
		t.Fatalf("write .cenci/config.json: %v", err)
	}

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("expected an unrecognized sandbox.plugins value to exit 1 (hard fail, not a usage error), got %T %v\n%s", err, err, output)
	}
	if !strings.Contains(string(output), "config.json") {
		t.Errorf("expected a path-bearing error naming config.json, got:\n%s", output)
	}
	if !strings.Contains(string(output), "bogus-plugin") {
		t.Errorf("expected the error to name the offending value \"bogus-plugin\", got:\n%s", output)
	}
}

// -- ticket #1016: sandboxEnv.forward at the command level ------------------
//
// The user fleet config lives under the fixture home's .config (auditSecurityEnv
// and auditFakeRuntimeCmd pin XDG_CONFIG_HOME there), written with
// writeFleetConfigFixture.

// TestAudit_ConfiguredForward_JSONListsSecretAndOneWeakening: a configured,
// set MY_THING (matching none of the secret suffixes) is forwardedEnv
// secret:true, a configured but unset name has no entry, exactly one
// boundaryWeakenings entry names the forward with exactly the existing
// {option, active, effect} keys, and the value is nowhere in the output.
func TestAudit_ConfiguredForward_JSONListsSecretAndOneWeakening(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	writeFleetConfigFixture(t, home, `{"sandboxEnv":{"forward":["MY_THING","UNSET_THING"]}}`)
	const sentinel = "sk-cenci-sentinel-audit-my-thing"

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = append(auditSecurityEnv(t, home, t.TempDir()), "MY_THING="+sentinel, "UNSET_THING=", "CONTEXT7_API_KEY=")
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed struct {
		ForwardedEnv []struct {
			Name   string `json:"name"`
			Secret bool   `json:"secret"`
		} `json:"forwardedEnv"`
		BoundaryWeakenings []map[string]any `json:"boundaryWeakenings"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}

	var foundMine bool
	for _, f := range parsed.ForwardedEnv {
		switch f.Name {
		case "MY_THING":
			foundMine = true
			if !f.Secret {
				t.Errorf("forwardedEnv MY_THING secret = false, want true")
			}
		case "UNSET_THING":
			t.Errorf("forwardedEnv lists the unset configured name UNSET_THING: %+v", parsed.ForwardedEnv)
		}
	}
	if !foundMine {
		t.Errorf("forwardedEnv has no MY_THING entry: %+v", parsed.ForwardedEnv)
	}

	if len(parsed.BoundaryWeakenings) != 1 {
		t.Fatalf("boundaryWeakenings = %v, want exactly one entry", parsed.BoundaryWeakenings)
	}
	entry := parsed.BoundaryWeakenings[0]
	if got := slices.Sorted(maps.Keys(entry)); !slices.Equal(got, []string{"active", "effect", "option"}) {
		t.Errorf("weakening entry keys = %v, want [active effect option]", got)
	}
	if entry["option"] != "sandboxEnv.forward" || entry["active"] != true {
		t.Errorf("weakening entry = %v, want option sandboxEnv.forward and active true", entry)
	}
	if effect, _ := entry["effect"].(string); !strings.Contains(effect, "MY_THING") {
		t.Errorf("weakening effect %q does not name MY_THING", effect)
	}
	if strings.Contains(string(output), sentinel) {
		t.Errorf("cenci audit --json leaked the MY_THING sentinel value:\n%s", output)
	}
}

// TestAudit_ConfiguredForward_TextOutputPrintsWeakeningsNotTheBaselineLine: the
// reassuring baseline line must not appear while a user-added secret crosses
// the boundary.
func TestAudit_ConfiguredForward_TextOutputPrintsWeakeningsNotTheBaselineLine(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	writeFleetConfigFixture(t, home, `{"sandboxEnv":{"forward":["MY_THING"]}}`)

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude")
	cmd.Env = append(auditSecurityEnv(t, home, t.TempDir()), "MY_THING=sentinel")
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit: %v\n%s", err, output)
	}
	out := string(output)
	if !strings.Contains(out, "⚠ Boundary weakenings") {
		t.Errorf("expected the ⚠ Boundary weakenings section, got:\n%s", out)
	}
	if strings.Contains(out, "none (default-safe baseline)") {
		t.Errorf("text output prints the baseline line although a configured secret is forwarded:\n%s", out)
	}
}

// TestAudit_MalformedForwardConfig_Exits1NamingRedactedEntryAndMakesNoRuntimeCall
// is the audit half of the "=" AC: `cenci audit` exits 1 (a plain config error,
// not usage exit 2) naming the config path, the key and FOO=<redacted> — never
// the text after the first "=" — and no ps/inspect call reaches the runtime.
func TestAudit_MalformedForwardConfig_Exits1NamingRedactedEntryAndMakesNoRuntimeCall(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	writeFleetConfigFixture(t, home, `{"sandboxEnv":{"forward":["FOO=bar"]}}`)
	configPath := filepath.Join(home, ".config", "cenci", "config.json")

	cmd, callLog := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude")
	output, err := cmd.CombinedOutput()

	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("expected exit 1 (hard config error, not a usage error), got %T %v\n%s", err, err, output)
	}
	// Strip the path first: it is host-derived (a temp dir named after the test)
	// and unrelated to the entry.
	out := string(output)
	if !strings.Contains(out, configPath) {
		t.Errorf("error does not name the config file %s:\n%s", configPath, out)
	}
	msg := strings.ReplaceAll(out, configPath, "<path>")
	if !strings.Contains(msg, "sandboxEnv.forward") {
		t.Errorf("error does not name the key sandboxEnv.forward:\n%s", msg)
	}
	if !strings.Contains(msg, "FOO=<redacted>") {
		t.Errorf("error does not show FOO=<redacted>:\n%s", msg)
	}
	if strings.Contains(msg, "bar") {
		t.Errorf("error leaks the value after the first '=':\n%s", msg)
	}
	if lines := callLogLines(t, callLog); len(lines) != 0 {
		t.Errorf("a malformed sandboxEnv.forward must make no runtime call, got:\n%s", strings.Join(lines, "\n"))
	}
}

// TestAudit_NeverStartsADaemon pins audit's read-only contract: no live
// event socket or PID file exists under CENCI_SOCKET_DIR after the run —
// audit must probe wiring read-only and never call daemon.EnsureRunning(),
// unlike Launch's resolveCenciWiring (see open_test.go's
// TestOpen_NoEventsSocket_LaunchesUnwiredWithWarning for the contrasting
// case where a launch DOES attempt to start the daemon).
func TestAudit_NeverStartsADaemon(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	xdg := t.TempDir()

	cmd := exec.Command(binaryPath, "audit")
	cmd.Env = auditSecurityEnv(t, home, xdg)
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit: %v\n%s", err, output)
	}

	socketPath := filepath.Join(xdg, "cenci", "cenci-events.sock")
	if _, statErr := os.Stat(socketPath); statErr == nil {
		t.Errorf("cenci audit must never start the daemon; found a live event socket at %s", socketPath)
	}
	pidPath := filepath.Join(xdg, "cenci", "cenci.pid")
	if _, statErr := os.Stat(pidPath); statErr == nil {
		t.Errorf("cenci audit must never start the daemon; found a PID file at %s", pidPath)
	}
}

// -- ticket #627: observed vs planned posture (command level) ---------------
//
// NOTE (red phase): main.go/audit_cmd.go do not yet swap to
// launcher.NewForAuditWithRuntime, and internal/sandbox/launcher does not
// yet expose Basis/InspectWarning/observed derivation — every test below
// currently observes the CURRENT command's always-planned, no-basis JSON/
// text output instead of the behavior asserted here. That is the intended
// red-phase state.

// TestAudit_JSONOutput_BasisPlannedByDefault_NoLiveRuntime covers the
// default hermetic case: with the fake runtime reporting nothing running,
// `cenci audit` must report basis:"planned" and no inspectWarning.
func TestAudit_JSONOutput_BasisPlannedByDefault_NoLiveRuntime(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}
	out := string(output)
	// `cenci audit --json` renders via json.MarshalIndent (unmodified by this
	// ticket), which always inserts a space after the colon — a compact
	// `"basis":"planned"` substring (no space) would never match this
	// command's actual indented output; every other JSON assertion in this
	// file either checks a bare key name or unmarshals into a struct rather
	// than a compact key:value substring, so this is a corrected test-authoring
	// bug, not a production-code/formatting change.
	if !strings.Contains(out, `"basis": "planned"`) {
		t.Errorf("expected \"basis\": \"planned\" with no running scoped container, got:\n%s", out)
	}
	if strings.Contains(out, `"inspectWarning"`) {
		t.Errorf("expected no \"inspectWarning\" field when inspection never failed, got:\n%s", out)
	}
}

// TestAudit_JSONOutput_RunningHostNetworkContainer_BasisRunningAndWeakened
// covers AC #1 at the command level: a running host-network container must
// be reported as weakened without the caller repeating --host-network.
func TestAudit_JSONOutput_RunningHostNetworkContainer_BasisRunningAndWeakened(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	scope := launcher.ComputeScope("claude", "", repo, home)

	t.Setenv("FAKE_PS", scope.ContainerName+"\n")
	t.Setenv("FAKE_OBSERVED_POSTURE", "cenci-sandbox:latest|host|runc||\n\n")

	cmd, _ := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude", "--json")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed struct {
		Basis   string `json:"basis"`
		Network struct {
			Mode     string `json:"mode"`
			Weakened bool   `json:"weakened"`
		} `json:"network"`
		BoundaryWeakenings []struct {
			Option string `json:"option"`
		} `json:"boundaryWeakenings"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}
	if parsed.Basis != "running" {
		t.Errorf("basis = %q, want %q", parsed.Basis, "running")
	}
	if parsed.Network.Mode != "host" || !parsed.Network.Weakened {
		t.Errorf("network = %+v, want host/weakened", parsed.Network)
	}
	found := false
	for _, w := range parsed.BoundaryWeakenings {
		if w.Option == "--host-network" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a --host-network boundary weakening reported automatically (no --host-network flag was passed), got %+v", parsed.BoundaryWeakenings)
	}
}

// TestAudit_JSONOutput_MalformedInspect_InspectWarningPlannedExit0 covers
// Q2/AC #9/#11 at the command level: a running container whose combined
// inspect probe returns unparsable output must still exit 0 and render
// basis:"planned" with a non-empty inspectWarning — never a hard failure,
// never a silent collapse to the default-safe baseline.
func TestAudit_JSONOutput_MalformedInspect_InspectWarningPlannedExit0(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	scope := launcher.ComputeScope("claude", "", repo, home)

	t.Setenv("FAKE_PS", scope.ContainerName+"\n")
	t.Setenv("FAKE_OBSERVED_POSTURE", "not-the-expected-shape\n")

	cmd, _ := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude", "--json")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json (malformed inspect) must exit 0, got %v\n%s", err, output)
	}

	var parsed struct {
		Basis          string `json:"basis"`
		InspectWarning string `json:"inspectWarning"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}
	if parsed.Basis != "planned" {
		t.Errorf("basis = %q, want %q on inspect failure (never collapse to running)", parsed.Basis, "planned")
	}
	if parsed.InspectWarning == "" {
		t.Errorf("inspectWarning is empty, want a non-empty warning on malformed inspect output")
	}
	if strings.Contains(string(output), "default-safe baseline") {
		t.Errorf("output claims the default-safe baseline despite an inspect failure, got:\n%s", output)
	}
}

// TestAudit_JSONOutput_InspectExecFailure_InspectWarningPlannedExit0 covers
// ticket #681 at the command level: the container disappearing between `ps`
// and `inspect` (the combined observed-inspect probe's EXEC itself failing,
// not a parse failure) must still exit 0 and render basis:"planned" with a
// non-empty inspectWarning — never a hard failure, never a silent collapse
// to the default-safe baseline. This exercises FAKE_OBSERVED_POSTURE_EXIT,
// which writeAuditFakeRuntime (audit_security_faketest_test.go:58) already
// honours — no fake change needed here.
func TestAudit_JSONOutput_InspectExecFailure_InspectWarningPlannedExit0(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	scope := launcher.ComputeScope("claude", "", repo, home)

	// t.Setenv must precede auditFakeRuntimeCmd: cmd.Env snapshots
	// os.Environ() at construction time.
	t.Setenv("FAKE_PS", scope.ContainerName+"\n")
	t.Setenv("FAKE_OBSERVED_POSTURE_EXIT", "1")

	cmd, _ := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude", "--json")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json (inspect exec failure) must exit 0, got %v\n%s", err, output)
	}

	var parsed struct {
		Basis          string `json:"basis"`
		InspectWarning string `json:"inspectWarning"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}
	if parsed.Basis != "planned" {
		t.Errorf("basis = %q, want %q on inspect exec failure (never collapse to running)", parsed.Basis, "planned")
	}
	if parsed.InspectWarning == "" {
		t.Errorf("inspectWarning is empty, want a non-empty warning on inspect exec failure")
	}
	if strings.Contains(string(output), "default-safe baseline") {
		t.Errorf("output claims the default-safe baseline despite an inspect exec failure, got:\n%s", output)
	}
}

// TestAudit_TextOutput_PsUnreachable_InspectWarningPlannedExit0 covers
// AC #9's ps/daemon-unreachable case at the command level: exit 0, a
// visible warning, no default-safe baseline claim.
func TestAudit_TextOutput_PsUnreachable_InspectWarningPlannedExit0(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()

	t.Setenv("FAKE_PS_EXIT", "1")

	cmd, _ := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit (ps/daemon unreachable) must exit 0, got %v\n%s", err, output)
	}
	out := string(output)
	if strings.Contains(out, "default-safe baseline") {
		t.Errorf("output claims the default-safe baseline despite a ps/daemon failure, got:\n%s", out)
	}
	// A multi-word phrase (not a bare "warning" substring): this test's own
	// HOME tempdir path (embedded in the narrative's credential-source
	// lines) contains the test function's name, which itself contains
	// "InspectWarning" — a bare substring check would accidentally match
	// that path text regardless of whether the command actually rendered a
	// warning.
	if !strings.Contains(strings.ToLower(out), "could not be") {
		t.Errorf("expected a visible warning explaining the running container's posture could not be verified, got:\n%s", out)
	}
}

// TestAudit_NoMutation_CallLogOnlyPsAndInspect is the command-level
// counterpart of internal/sandbox/launcher/audit_test.go's
// TestAudit_ObservedMode_NoMutation_CallLogOnlyPsAndInspect: with a running
// scoped container, `cenci audit` must issue only read-only ps/inspect
// calls, never a mutating verb.
func TestAudit_NoMutation_CallLogOnlyPsAndInspect(t *testing.T) {
	repo := auditRepoDir(t)
	home := t.TempDir()
	scope := launcher.ComputeScope("claude", "", repo, home)

	t.Setenv("FAKE_PS", scope.ContainerName+"\n")

	cmd, callLog := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit: %v\n%s", err, output)
	}

	data, err := os.ReadFile(callLog)
	if err != nil {
		t.Fatalf("read call log: %v", err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		t.Fatal("expected at least a ps call in the call log, got none")
	}
	for _, line := range strings.Split(trimmed, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if verb := fields[0]; verb != "ps" && verb != "inspect" {
			t.Errorf("audit issued a non-read-only runtime call %q; want only ps/inspect, full log:\n%s", line, data)
		}
	}
}

// -- ticket #1803: Azure staging needs a host grant and a compatible image ------

// azureRequestingRepoDir returns the symlink-resolved root of an audit fixture
// repository whose .cenci/config.json sets `sandbox.azure: true`: the root is
// the canonical form a host grant must list.
func azureRequestingRepoDir(t *testing.T) string {
	t.Helper()
	repo, err := filepath.EvalSymlinks(auditRepoDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".cenci"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".cenci", "config.json"), []byte(`{"sandbox":{"azure":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

// TestAudit_AzureRequestOnTheSharedImage_StagesNothingAndSaysWhy is the P8
// reproduction. A host with a dummy Azure profile and a repository that sets
// `sandbox.azure: true` but has no .cenci/Dockerfile selects the shared image,
// which never provides the Azure CLI. `cenci audit --json` therefore lists no
// azure-creds mount, with the reason no-grant while the host has not granted the
// repository and capability-unsupported once it has; no audit output carries a
// value from the profile.
func TestAudit_AzureRequestOnTheSharedImage_StagesNothingAndSaysWhy(t *testing.T) {
	const (
		subscription = "00000000-subscription-sentinel-1803"
		token        = "msal-refresh-token-sentinel-1803"
		secret       = "service-principal-secret-sentinel-1803"
	)
	repo := azureRequestingRepoDir(t)
	home := t.TempDir()
	for name, body := range map[string]string{
		"azureProfile.json":              `{"subscriptions":[{"id":"` + subscription + `"}]}`,
		"msal_token_cache.json":          `{"RefreshToken":{"secret":"` + token + `"}}`,
		"service_principal_entries.json": `[{"client_secret":"` + secret + `"}]`,
	} {
		if err := os.MkdirAll(filepath.Join(home, ".azure"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".azure", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	runAudit := func(t *testing.T, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(binaryPath, append([]string{"audit", "--agent", "claude"}, args...)...)
		cmd.Env = auditSecurityEnv(t, home, t.TempDir())
		cmd.Dir = repo
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("cenci audit %v: %v\n%s", args, err, output)
		}
		for _, s := range []string{subscription, token, secret} {
			if strings.Contains(string(output), s) {
				t.Errorf("cenci audit %v output carries the Azure profile value %q:\n%s", args, s, output)
			}
		}
		return output
	}

	for _, tc := range []struct {
		name       string
		grant      bool
		wantReason string
		wantRemedy string
	}{
		{"no host grant", false, "no-grant", "sandboxAzure.repositories"},
		{"with a host grant", true, "capability-unsupported", "cenci sandbox build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.grant {
				body, err := json.Marshal(map[string]any{"sandboxAzure": map[string]any{
					"repositories":       []string{repo},
					"deniedRepositories": []string{},
				}})
				if err != nil {
					t.Fatal(err)
				}
				writeFleetConfigFixture(t, home, string(body))
			}

			output := runAudit(t, "--json")
			var parsed struct {
				Image struct {
					Reference string `json:"reference"`
					Type      string `json:"type"`
				} `json:"image"`
				Mounts []struct {
					Kind        string `json:"kind"`
					Destination string `json:"destination"`
				} `json:"mounts"`
				AzureCredentials struct {
					Staged bool   `json:"staged"`
					Reason string `json:"reason"`
					Remedy string `json:"remedy"`
				} `json:"azureCredentials"`
			}
			if err := json.Unmarshal(output, &parsed); err != nil {
				t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
			}
			if parsed.Image.Reference != launcher.MonolithImage || parsed.Image.Type != launcher.ImageTypeMonolith {
				t.Errorf("image = %+v, want the shared image %q", parsed.Image, launcher.MonolithImage)
			}
			for _, m := range parsed.Mounts {
				if m.Kind == launcher.MountKindAzureCreds || strings.Contains(m.Destination, "host-azure-creds") {
					t.Errorf("audit lists the Azure mount %+v although nothing can be staged", m)
				}
			}
			if parsed.AzureCredentials.Staged || parsed.AzureCredentials.Reason != tc.wantReason {
				t.Errorf("azureCredentials = %+v, want staged false with reason %q", parsed.AzureCredentials, tc.wantReason)
			}
			if !strings.Contains(parsed.AzureCredentials.Remedy, tc.wantRemedy) || strings.ContainsAny(parsed.AzureCredentials.Remedy, "\r\n") {
				t.Errorf("remedy %q is not one line naming %q", parsed.AzureCredentials.Remedy, tc.wantRemedy)
			}

			text := string(runAudit(t))
			if got := strings.Count(text, tc.wantReason); got != 1 {
				t.Errorf("the text report names the reason %q on %d places, want exactly one line:\n%s", tc.wantReason, got, text)
			}
		})
	}
}

// TestAudit_AzureWithdrawnGrantOnARunningContainer_ReportsItStillStaged is the
// #1894 reproduction through the binary: the host grants nothing, yet the
// running container was created with the Azure staging mounts. The report says
// both, on separate fields.
func TestAudit_AzureWithdrawnGrantOnARunningContainer_ReportsItStillStaged(t *testing.T) {
	repo := azureRequestingRepoDir(t)
	home := t.TempDir()
	scope := launcher.ComputeScope("claude", "", repo, home)

	observed := "cenci-sandbox:latest|bridge|runc||\n" + repo + "::/workspace::true\n"
	for _, name := range []string{"azureProfile.json", "msal_token_cache.json", "service_principal_entries.json"} {
		observed += filepath.Join(home, ".azure", name) + "::/tmp/host-azure-creds/" + name + "::false\n"
	}
	t.Setenv("FAKE_PS", scope.ContainerName+"\n")
	t.Setenv("FAKE_OBSERVED_POSTURE", observed+"\n")

	cmd, _ := auditFakeRuntimeCmd(t, repo, home, "audit", "--agent", "claude", "--json")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cenci audit --json: %v\n%s", err, output)
	}

	var parsed struct {
		Basis                 string `json:"basis"`
		AzureContainerStaging string `json:"azureContainerStaging"`
		AzureCredentials      struct {
			Staged bool   `json:"staged"`
			Reason string `json:"reason"`
		} `json:"azureCredentials"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil {
		t.Fatalf("cenci audit --json produced invalid JSON: %v\noutput:\n%s", err, output)
	}
	if parsed.Basis != launcher.PostureBasisRunning {
		t.Fatalf("basis = %q, want %q:\n%s", parsed.Basis, launcher.PostureBasisRunning, output)
	}
	if parsed.AzureContainerStaging != "staged" {
		t.Errorf("azureContainerStaging = %q, want %q:\n%s", parsed.AzureContainerStaging, "staged", output)
	}
	if parsed.AzureCredentials.Staged || parsed.AzureCredentials.Reason != "no-grant" {
		t.Errorf("azureCredentials = %+v, want staged false with reason no-grant", parsed.AzureCredentials)
	}
}

// TestAudit_MalformedAzureGrant_Exits1NamingTheHostConfig is the audit half of P21
// at the command level: a malformed sandboxAzure block in the host config fails
// the audit of a repository that requests Azure, naming the file, rather than
// reporting a silent no-grant.
func TestAudit_MalformedAzureGrant_Exits1NamingTheHostConfig(t *testing.T) {
	repo := azureRequestingRepoDir(t)
	home := t.TempDir()
	writeFleetConfigFixture(t, home, `{"sandboxAzure":{"repositories":["relative/repo"]}}`)

	cmd := exec.Command(binaryPath, "audit", "--agent", "claude", "--json")
	cmd.Env = auditSecurityEnv(t, home, t.TempDir())
	cmd.Dir = repo
	output, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 1 {
		t.Fatalf("expected a malformed sandboxAzure block to exit 1, got %T %v\n%s", err, err, output)
	}
	if want := filepath.Join(home, ".config", "cenci", "config.json"); !strings.Contains(string(output), want) {
		t.Errorf("the error does not name the host config file %q:\n%s", want, output)
	}
}
