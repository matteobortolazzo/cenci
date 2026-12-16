package launcher

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
)

// Values planted in the dummy host Azure profile. No output of the launcher may
// ever carry them: the decision reports a reason and a remedy, never contents.
const (
	azureSentinelSubscription = "00000000-subscription-sentinel-1803"
	azureSentinelToken        = "msal-refresh-token-sentinel-1803"
	azureSentinelSecret       = "service-principal-secret-sentinel-1803"
)

// azureTestBaseTag is the base tag the engines below carry, so an image labelled
// with it is current and one labelled with anything else is stale.
const azureTestBaseTag = "abc123def456"

// writeAzureCreds writes a full host-shaped ~/.azure auth set under home,
// plus the non-auth clutter (`az` telemetry and command caches) that shares
// that directory and must never be staged. The auth files carry the sentinel
// values above.
func writeAzureCreds(t *testing.T, home string) {
	t.Helper()
	writeFile(t, filepath.Join(home, ".azure", "azureProfile.json"), `{"subscriptions":[{"id":"`+azureSentinelSubscription+`"}]}`)
	writeFile(t, filepath.Join(home, ".azure", "msal_token_cache.json"), `{"RefreshToken":{"secret":"`+azureSentinelToken+`"}}`)
	writeFile(t, filepath.Join(home, ".azure", "service_principal_entries.json"), `[{"client_secret":"`+azureSentinelSecret+`"}]`)
	writeFile(t, filepath.Join(home, ".azure", "telemetry.txt"), "telemetry")
	writeFile(t, filepath.Join(home, ".azure", "commands", "2026-01-01.log"), "log")
}

// requireNoAzureSentinels fails when text carries any value from the dummy
// profile written by writeAzureCreds.
func requireNoAzureSentinels(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{azureSentinelSubscription, azureSentinelToken, azureSentinelSecret} {
		if strings.Contains(text, s) {
			t.Errorf("%s carries the Azure profile value %q", what, s)
		}
	}
}

// writeSandboxConfig writes a .cenci/config.json into repo.
func writeSandboxConfig(t *testing.T, repo, body string) {
	t.Helper()
	writeFile(t, filepath.Join(repo, ".cenci", "config.json"), body)
}

// azureLabels is what `image inspect --format '{{json .Config.Labels}}'` prints
// for an image whose Azure CLI label is cli and whose base version is base.
func azureLabels(cli, base string) string {
	return `{"cenci.tool.azure-cli":"` + cli + `","cenci.base-version":"` + base + `"}`
}

// azureScenario is one combination of the inputs the single Azure staging
// decision reads.
type azureScenario struct {
	request   bool   // the repository's `sandbox.azure: true` tool request
	grant     bool   // the repository root is in sandboxAzure.repositories
	deny      bool   // the repository root is in sandboxAzure.deniedRepositories
	repoImage bool   // a .cenci/Dockerfile exists, so the repository's own image is selected
	labels    string // what `image inspect` prints for that image ("" = nothing)
}

// azureStageable is every input the decision needs to stage: requested,
// granted, and a repository image built current with the Azure CLI.
var azureStageable = azureScenario{request: true, grant: true, repoImage: true, labels: azureLabels("present", azureTestBaseTag)}

// azureHost is a hermetic host for the Azure staging decision: a private HOME
// with a full dummy ~/.azure, the fleet config path under it (pinned through
// XDG_CONFIG_HOME so a developer's real config can never be read), a fake
// docker that logs every call, and a git repository as the working directory.
type azureHost struct {
	home, repo, config, callLog string
}

func newAzureHost(t *testing.T) azureHost {
	t.Helper()
	repo := newAuditTestRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Chdir(repo)
	callLog := dryRunWithCallLog(t)
	writeAzureCreds(t, home)
	return azureHost{home: home, repo: repo, config: filepath.Join(home, ".config", "cenci", "config.json"), callLog: callLog}
}

// writeGrant writes the host-only sandboxAzure block with both lists present.
func (h azureHost) writeGrant(t *testing.T, repositories, denied []string) {
	t.Helper()
	if repositories == nil {
		repositories = []string{}
	}
	if denied == nil {
		denied = []string{}
	}
	body, err := json.Marshal(map[string]any{"sandboxAzure": map[string]any{
		"repositories":       repositories,
		"deniedRepositories": denied,
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, h.config, string(body))
}

// apply writes the repository config, the host config, the repository image and
// the scripted image labels that make up s.
func (h azureHost) apply(t *testing.T, s azureScenario) {
	t.Helper()
	request := "false"
	if s.request {
		request = "true"
	}
	writeSandboxConfig(t, h.repo, `{"sandbox":{"azure":`+request+`}}`)
	var granted, denied []string
	if s.grant {
		granted = []string{h.repo}
	}
	if s.deny {
		denied = []string{h.repo}
	}
	if s.grant || s.deny {
		h.writeGrant(t, granted, denied)
	}
	if s.repoImage {
		writeFile(t, filepath.Join(h.repo, ".cenci", "Dockerfile"), "FROM cenci-sandbox-base\n")
	}
	t.Setenv("FAKE_IMAGE_LABELS", s.labels)
}

// azureDryRunEngine is the launch-side engine: a docker runtime resolved off the
// fake on PATH and a current base tag, so the image's labels can classify.
func azureDryRunEngine() *Engine {
	return &Engine{Runtime: "docker", BaseTag: azureTestBaseTag, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
}

// azureAuditEngine is the audit-side engine over a fake runtime with a current
// base tag. It returns the fake's call log.
func azureAuditEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	eng, callLog := auditEngineWithFakeRuntime(t)
	eng.BaseTag = azureTestBaseTag
	return eng, callLog
}

// wantAzureMounts are the read-only staging binds a staged launch creates.
func wantAzureMounts(home string) []string {
	var mounts []string
	for _, name := range azureCredFiles {
		mounts = append(mounts, filepath.Join(home, ".azure", name)+":"+azureCredsStageDir+"/"+name+":ro")
	}
	return mounts
}

// azureArgvTokens is the part of an argv a failure message needs: the tokens
// that mention Azure, not the whole create line.
func azureArgvTokens(argv []string) string {
	var tokens []string
	for _, a := range argv {
		if strings.Contains(strings.ToLower(a), "azure") {
			tokens = append(tokens, a)
		}
	}
	return strings.Join(tokens, " ")
}

func requireAzureMounts(t *testing.T, argv []string, home string) {
	t.Helper()
	for _, want := range wantAzureMounts(home) {
		if !containsSubsequence(argv, []string{"-v", want}) {
			t.Errorf("create argv is missing the read-only Azure mount %q; its Azure tokens: %s", want, azureArgvTokens(argv))
		}
	}
}

func requireNoAzureMounts(t *testing.T, argv []string) {
	t.Helper()
	for _, a := range argv {
		if strings.Contains(a, azureCredsStageDir) || strings.Contains(a, "/.azure/") {
			t.Errorf("create argv stages Azure credentials (%q) although the decision is not staged", a)
		}
	}
}

func requireStagingLabel(t *testing.T, argv []string, want string) {
	t.Helper()
	if !containsSubsequence(argv, []string{"--label", "cenci-sand.azure-staging=" + want}) {
		t.Errorf("create argv does not carry --label cenci-sand.azure-staging=%s; its Azure tokens: %s", want, azureArgvTokens(argv))
	}
}

// requireDecision checks the reported decision of one posture.
func requireDecision(t *testing.T, what string, got AzureCredentialsPosture, staged bool, reason string) {
	t.Helper()
	if got.Staged != staged || got.Reason != reason {
		t.Errorf("%s decision = staged %v reason %q, want staged %v reason %q", what, got.Staged, got.Reason, staged, reason)
	}
	if staged {
		if got.Remedy != "" {
			t.Errorf("%s remedy = %q, want empty when staged", what, got.Remedy)
		}
		return
	}
	if got.Remedy == "" {
		t.Errorf("%s remedy is empty for the blocked reason %q", what, reason)
	}
	if strings.ContainsAny(got.Remedy, "\r\n") {
		t.Errorf("%s remedy is not one line: %q", what, got.Remedy)
	}
	requireNoAzureSentinels(t, what+" remedy", got.Remedy)
}

// TestDryRun_CreateArgv_StagesAzureCredsOnlyWhenRequestedGrantedAndSupported is
// the P4/P5 gate. Azure credentials reach a cloud subscription, so a repository's
// `sandbox.azure` request, a built image that has the CLI, or both together stage
// nothing: only the host's grant, plus the request and an image that provides the
// CLI, adds the read-only mounts. A host with a full ~/.azure sits under every
// row.
func TestDryRun_CreateArgv_StagesAzureCredsOnlyWhenRequestedGrantedAndSupported(t *testing.T) {
	supported := azureLabels("present", azureTestBaseTag)
	for _, tc := range []struct {
		name       string
		scenario   azureScenario
		wantStaged bool
		wantReason string
	}{
		{"no request", azureScenario{}, false, "not-requested"},
		{"the request alone", azureScenario{request: true}, false, "no-grant"},
		{"the request on an image that has the CLI, no grant", azureScenario{request: true, repoImage: true, labels: supported}, false, "no-grant"},
		{"a grant on a supported image, no request", azureScenario{grant: true, repoImage: true, labels: supported}, false, "not-requested"},
		{"request and grant on the shared image", azureScenario{request: true, grant: true}, false, "capability-unsupported"},
		{"request, grant and a supported image", azureStageable, true, "staged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAzureHost(t)
			h.apply(t, tc.scenario)

			plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
			if err != nil {
				t.Fatalf("DryRun: %v", err)
			}
			requireDecision(t, "DryRun posture", plan.Posture.AzureCredentials, tc.wantStaged, tc.wantReason)
			if tc.wantStaged {
				requireAzureMounts(t, plan.CreateArgv, h.home)
				requireStagingLabel(t, plan.CreateArgv, "staged")
				return
			}
			requireNoAzureMounts(t, plan.CreateArgv)
			requireStagingLabel(t, plan.CreateArgv, "none")
		})
	}
}

// plantAzureDependencies writes an Azure SDK dependency into the repository in
// each manifest shape an ecosystem uses, so no one manifest reading could turn
// a detected dependency into a staging decision unnoticed.
func plantAzureDependencies(t *testing.T, repo string) {
	t.Helper()
	writeFile(t, filepath.Join(repo, "package.json"), `{"dependencies":{"@azure/identity":"^4.0.0","@azure/storage-blob":"^12.0.0"}}`)
	writeFile(t, filepath.Join(repo, "requirements.txt"), "azure-identity==1.15.0\nazure-storage-blob==12.19.0\n")
	writeFile(t, filepath.Join(repo, "src", "App.csproj"), `<Project Sdk="Microsoft.NET.Sdk"><ItemGroup><PackageReference Include="Azure.Identity" Version="1.10.0" /></ItemGroup></Project>`)
	writeFile(t, filepath.Join(repo, "go.mod"), "module example.com/app\n\ngo 1.22\n\nrequire github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.5.0\n")
}

// TestAzureDecision_DetectedAzureDependencyAddsNoStagingMount is the "a detected
// dependency alone adds no Azure staging mount" half of P4. A repository that
// depends on an Azure SDK in every common manifest still stages nothing without
// the host's grant: not with no request, and not with the request on an image
// that has the CLI. The control row keeps the assertion from being vacuous: with
// the same manifests present, request, grant and a supported image do stage.
func TestAzureDecision_DetectedAzureDependencyAddsNoStagingMount(t *testing.T) {
	supported := azureLabels("present", azureTestBaseTag)
	for _, tc := range []struct {
		name       string
		scenario   azureScenario
		wantStaged bool
		wantReason string
	}{
		{"no request and no grant", azureScenario{repoImage: true, labels: supported}, false, "not-requested"},
		{"the request without a grant", azureScenario{request: true, repoImage: true, labels: supported}, false, "no-grant"},
		{"control: request, grant and a supported image", azureStageable, true, "staged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAzureHost(t)
			h.apply(t, tc.scenario)
			plantAzureDependencies(t, h.repo)

			plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
			if err != nil {
				t.Fatalf("DryRun: %v", err)
			}
			requireDecision(t, "DryRun", plan.Posture.AzureCredentials, tc.wantStaged, tc.wantReason)

			eng, _ := azureAuditEngine(t)
			posture, err := eng.Audit(Options{Agent: "claude"})
			if err != nil {
				t.Fatalf("Audit: %v", err)
			}
			requireDecision(t, "Audit", posture.AzureCredentials, tc.wantStaged, tc.wantReason)
			auditMounts := 0
			for _, m := range posture.Mounts {
				if m.Kind == MountKindAzureCreds {
					auditMounts++
				}
			}

			if tc.wantStaged {
				requireAzureMounts(t, plan.CreateArgv, h.home)
				requireStagingLabel(t, plan.CreateArgv, "staged")
				if auditMounts != len(azureCredFiles) {
					t.Errorf("Audit lists %d Azure mounts, want %d", auditMounts, len(azureCredFiles))
				}
				return
			}
			requireNoAzureMounts(t, plan.CreateArgv)
			requireStagingLabel(t, plan.CreateArgv, "none")
			if auditMounts != 0 {
				t.Errorf("Audit lists %d Azure mounts for a repository with only a detected dependency, want none", auditMounts)
			}
		})
	}
}

// TestDryRun_CreateArgv_StagesOnlyAzureAuthFiles pins the narrow staging set:
// ~/.azure also holds telemetry, command caches and logs that can run to
// hundreds of megabytes and are not auth — binding the whole directory would
// hand all of it to the container.
func TestDryRun_CreateArgv_StagesOnlyAzureAuthFiles(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureStageable)

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if !plan.Posture.AzureCredentials.Staged {
		t.Fatalf("the fixture must stage for this test to mean anything, got %+v", plan.Posture.AzureCredentials)
	}
	joined := strings.Join(plan.CreateArgv, " ")
	for _, unwanted := range []string{"telemetry.txt", "commands"} {
		if strings.Contains(joined, "/.azure/"+unwanted) {
			t.Errorf("CreateArgv stages the non-auth ~/.azure entry %q:\n%s", unwanted, joined)
		}
	}
	if strings.Contains(joined, h.home+"/.azure:") {
		t.Errorf("CreateArgv binds the whole ~/.azure directory instead of the individual auth files:\n%s", joined)
	}
}

// TestDryRun_CreateArgv_SkipsAbsentAzureCredFiles covers the common partial
// case: a user-account login writes azureProfile.json and
// msal_token_cache.json but never service_principal_entries.json. An absent
// file must simply not be mounted — docker would otherwise create a
// directory at the host path and the container would see a directory where
// `az` expects a file.
func TestDryRun_CreateArgv_SkipsAbsentAzureCredFiles(t *testing.T) {
	h := newAzureHost(t)
	if err := os.RemoveAll(filepath.Join(h.home, ".azure")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(h.home, ".azure", "azureProfile.json"), `{"subscriptions":[]}`)
	h.apply(t, azureStageable)

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	if !plan.Posture.AzureCredentials.Staged {
		t.Fatalf("the fixture must stage for this test to mean anything, got %+v", plan.Posture.AzureCredentials)
	}
	joined := strings.Join(plan.CreateArgv, " ")
	if !strings.Contains(joined, azureCredsStageDir+"/azureProfile.json:ro") {
		t.Errorf("CreateArgv missing the present azureProfile.json mount:\n%s", joined)
	}
	if strings.Contains(joined, "service_principal_entries.json") {
		t.Errorf("CreateArgv stages an absent Azure credential file:\n%s", joined)
	}
}

// TestDryRun_MalformedSandboxAzure_FailsClosed pins the #632 fail-closed
// rule for the new key: a wrong-typed "sandbox.azure" is a hard error, never
// a silent "no credentials staged" that would surface inside the sandbox as
// a mysteriously broken `az login`.
func TestDryRun_MalformedSandboxAzure_FailsClosed(t *testing.T) {
	repo := newAuditTestRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Chdir(repo)
	setFakeDockerNotRunning(t)
	writeSandboxConfig(t, repo, `{"sandbox":{"azure":"yes"}}`)

	if _, err := dryRunEngine().DryRun(Options{Agent: "claude"}); err == nil {
		t.Fatal("DryRun succeeded with a non-boolean sandbox.azure; want a hard error")
	} else if !strings.Contains(err.Error(), "azure") {
		t.Errorf("error does not name the offending key: %v", err)
	}
}

// TestAzureDecision_EachBlockedStateHasOneClosedSetReasonAndARemedy is the P6
// table, asserted on both consumers of the one decision: DryRun (create argv
// plus its posture) and Audit. Every blocked state carries no Azure staging
// mount, exactly one reason from the closed set, and a one-line remedy that
// names the host key or the build command and nothing sensitive; the reason
// order is not-requested, denied, no-grant, then the image's capability.
func TestAzureDecision_EachBlockedStateHasOneClosedSetReasonAndARemedy(t *testing.T) {
	supported := azureLabels("present", azureTestBaseTag)
	const build = "cenci sandbox build"
	for _, tc := range []struct {
		name       string
		scenario   azureScenario
		wantReason string
		wantRemedy string
	}{
		{"not requested", azureScenario{grant: true, repoImage: true, labels: supported}, "not-requested", ""},
		{"denied beats the grant", azureScenario{request: true, grant: true, deny: true, repoImage: true, labels: supported}, "denied", "sandboxAzure.deniedRepositories"},
		{"denied without a grant", azureScenario{request: true, deny: true, repoImage: true, labels: supported}, "denied", "sandboxAzure.deniedRepositories"},
		{"denied beats an unsupported image", azureScenario{request: true, grant: true, deny: true}, "denied", "sandboxAzure.deniedRepositories"},
		{"no grant", azureScenario{request: true, repoImage: true, labels: supported}, "no-grant", "sandboxAzure.repositories"},
		{"no grant beats an unsupported image", azureScenario{request: true}, "no-grant", "sandboxAzure.repositories"},
		{"unsupported repository image", azureScenario{request: true, grant: true, repoImage: true, labels: azureLabels("absent", azureTestBaseTag)}, "capability-unsupported", build},
		{"unsupported shared image", azureScenario{request: true, grant: true}, "capability-unsupported", build},
		{"unverifiable custom recipe", azureScenario{request: true, grant: true, repoImage: true, labels: azureLabels("unverified", azureTestBaseTag)}, "capability-unverifiable", build},
		{"unverifiable image with no readable labels", azureScenario{request: true, grant: true, repoImage: true}, "capability-unverifiable", build},
		{"stale image", azureScenario{request: true, grant: true, repoImage: true, labels: azureLabels("present", "000000000000")}, "capability-stale", build},
		{"staged", azureStageable, "staged", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAzureHost(t)
			h.apply(t, tc.scenario)
			staged := tc.wantReason == "staged"

			plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
			if err != nil {
				t.Fatalf("DryRun: %v", err)
			}
			requireDecision(t, "DryRun", plan.Posture.AzureCredentials, staged, tc.wantReason)

			eng, _ := azureAuditEngine(t)
			posture, err := eng.Audit(Options{Agent: "claude"})
			if err != nil {
				t.Fatalf("Audit: %v", err)
			}
			requireDecision(t, "Audit", posture.AzureCredentials, staged, tc.wantReason)
			if posture.AzureCredentials != plan.Posture.AzureCredentials {
				t.Errorf("Audit decided %+v but DryRun decided %+v: they share one decision", posture.AzureCredentials, plan.Posture.AzureCredentials)
			}

			if tc.wantRemedy != "" && !strings.Contains(plan.Posture.AzureCredentials.Remedy, tc.wantRemedy) {
				t.Errorf("remedy %q does not name %q", plan.Posture.AzureCredentials.Remedy, tc.wantRemedy)
			}
			auditMounts := 0
			for _, m := range posture.Mounts {
				if m.Kind == MountKindAzureCreds {
					auditMounts++
				}
			}
			if staged {
				requireAzureMounts(t, plan.CreateArgv, h.home)
				if auditMounts != len(azureCredFiles) {
					t.Errorf("Audit lists %d Azure mounts, want %d", auditMounts, len(azureCredFiles))
				}
				return
			}
			requireNoAzureMounts(t, plan.CreateArgv)
			if auditMounts != 0 {
				t.Errorf("Audit lists %d Azure mounts for the blocked reason %q, want none", auditMounts, tc.wantReason)
			}
		})
	}
}

// TestAzureDecision_GrantDoesNotCoverAnotherRepository is P18: the grant names a
// repository root, so a second repository that also requests Azure, and shares
// the host and its image, still gets no-grant and no mount.
func TestAzureDecision_GrantDoesNotCoverAnotherRepository(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureStageable)

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun (granted repository): %v", err)
	}
	requireDecision(t, "the granted repository", plan.Posture.AzureCredentials, true, "staged")

	other := newAuditTestRepo(t)
	writeSandboxConfig(t, other, `{"sandbox":{"azure":true}}`)
	writeFile(t, filepath.Join(other, ".cenci", "Dockerfile"), "FROM cenci-sandbox-base\n")
	t.Chdir(other)

	plan, err = azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun (second repository): %v", err)
	}
	requireDecision(t, "the second repository", plan.Posture.AzureCredentials, false, "no-grant")
	requireNoAzureMounts(t, plan.CreateArgv)
}

// TestAzureDecision_DenialWinsOverTheGrant is P19: one repository listed in both
// sandboxAzure.repositories and sandboxAzure.deniedRepositories is denied.
func TestAzureDecision_DenialWinsOverTheGrant(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureScenario{request: true, grant: true, deny: true, repoImage: true, labels: azureLabels("present", azureTestBaseTag)})

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	requireDecision(t, "DryRun", plan.Posture.AzureCredentials, false, "denied")
	requireNoAzureMounts(t, plan.CreateArgv)
}

// TestAzureDecision_RepositoryConfigCannotGrantItself is P20: a `sandboxAzure`
// key inside the repository's own .cenci/config.json is committed by whoever
// controls the repository, so it grants nothing.
func TestAzureDecision_RepositoryConfigCannotGrantItself(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureScenario{request: true, repoImage: true, labels: azureLabels("present", azureTestBaseTag)})
	writeSandboxConfig(t, h.repo, `{"sandbox":{"azure":true},"sandboxAzure":{"repositories":["`+h.repo+`"]}}`)

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	requireDecision(t, "DryRun", plan.Posture.AzureCredentials, false, "no-grant")
	requireNoAzureMounts(t, plan.CreateArgv)

	eng, _ := azureAuditEngine(t)
	posture, err := eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	requireDecision(t, "Audit", posture.AzureCredentials, false, "no-grant")
}

// TestAzureDecision_MalformedHostGrant_FailsLaunchAndAuditNamingTheConfigFile is
// P21 with the Q4 strictness: a relative or non-canonical entry, a non-array
// list, an unknown key (a typo in deniedRepositories must not silently grant)
// and a non-object block fail both the launch preview and the audit with an
// error that names the host config file, before any runtime call — never a
// silent no-grant.
func TestAzureDecision_MalformedHostGrant_FailsLaunchAndAuditNamingTheConfigFile(t *testing.T) {
	cases := []struct {
		name string
		body func(repo string) string
	}{
		{"relative repository entry", func(string) string { return `{"sandboxAzure":{"repositories":["relative/repo"]}}` }},
		{"trailing slash", func(repo string) string { return `{"sandboxAzure":{"repositories":["` + repo + `/"]}}` }},
		{"dot-dot entry", func(repo string) string {
			return `{"sandboxAzure":{"repositories":["` + repo + `/../` + filepath.Base(repo) + `"]}}`
		}},
		{"repositories is a string", func(repo string) string { return `{"sandboxAzure":{"repositories":"` + repo + `"}}` }},
		{"repositories is null", func(string) string { return `{"sandboxAzure":{"repositories":null}}` }},
		{"repositories is an object", func(string) string { return `{"sandboxAzure":{"repositories":{}}}` }},
		{"repositories holds a number", func(string) string { return `{"sandboxAzure":{"repositories":[1]}}` }},
		{"relative denied entry", func(string) string { return `{"sandboxAzure":{"deniedRepositories":["relative/repo"]}}` }},
		{"deniedRepositories is a string", func(string) string { return `{"sandboxAzure":{"deniedRepositories":"x"}}` }},
		{"deniedRepositories is null", func(string) string { return `{"sandboxAzure":{"deniedRepositories":null}}` }},
		{"unknown key", func(repo string) string {
			return `{"sandboxAzure":{"repositories":["` + repo + `"],"deniedRepositorys":["` + repo + `"]}}`
		}},
		{"block is an array", func(string) string { return `{"sandboxAzure":[]}` }},
		{"block is a string", func(string) string { return `{"sandboxAzure":"yes"}` }},
		{"block is null", func(string) string { return `{"sandboxAzure":null}` }},
		{"block is a boolean", func(string) string { return `{"sandboxAzure":true}` }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newAzureHost(t)
			h.apply(t, azureStageable)
			writeFile(t, h.config, tc.body(h.repo))

			_, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
			if err == nil {
				t.Fatal("DryRun accepted a malformed sandboxAzure block")
			}
			if !strings.Contains(err.Error(), h.config) {
				t.Errorf("DryRun error does not name the host config file %q: %v", h.config, err)
			}
			if calls := readCallLog(t, h.callLog); len(calls) != 0 {
				t.Errorf("the refusal came after runtime calls: %q", calls)
			}

			eng, auditLog := azureAuditEngine(t)
			if _, err := eng.Audit(Options{Agent: "claude"}); err == nil {
				t.Fatal("Audit accepted a malformed sandboxAzure block")
			} else if !strings.Contains(err.Error(), h.config) {
				t.Errorf("Audit error does not name the host config file %q: %v", h.config, err)
			}
			if calls := readCallLog(t, auditLog); len(calls) != 0 {
				t.Errorf("the audit refusal came after runtime calls: %q", calls)
			}
		})
	}

	t.Run("control: a well-formed grant reaches the runtime", func(t *testing.T) {
		h := newAzureHost(t)
		h.apply(t, azureStageable)
		if _, err := azureDryRunEngine().DryRun(Options{Agent: "claude"}); err != nil {
			t.Fatalf("DryRun: %v", err)
		}
		if len(readCallLog(t, h.callLog)) == 0 {
			t.Fatal("the fake runtime recorded nothing for a valid preview, so the no-call assertions above would be vacuous")
		}
	})
}

// TestAzureDecision_MalformedHostGrant_OnlyFailsRepositoriesThatRequestAzure is
// Q2: the host grant is read only for a repository that asked for Azure, so a
// malformed block fails every requesting repository and never one that did not.
func TestAzureDecision_MalformedHostGrant_OnlyFailsRepositoriesThatRequestAzure(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureScenario{request: false})
	writeFile(t, h.config, `{"sandboxAzure":"garbage"}`)

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun of a repository that does not request Azure: %v", err)
	}
	requireDecision(t, "DryRun", plan.Posture.AzureCredentials, false, "not-requested")

	eng, _ := azureAuditEngine(t)
	posture, err := eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit of a repository that does not request Azure: %v", err)
	}
	requireDecision(t, "Audit", posture.AzureCredentials, false, "not-requested")

	writeSandboxConfig(t, h.repo, `{"sandbox":{"azure":true}}`)
	if _, err := azureDryRunEngine().DryRun(Options{Agent: "claude"}); err == nil {
		t.Error("DryRun of a repository that requests Azure accepted the malformed block")
	}
}

// TestAzureDecision_HostConfigTrustChecks is Q5: the grant is read from a host
// file that must be trustworthy. A file other users can write, and a config
// that lives inside the workspace (where the repository could rewrite it), are
// hard errors that name the file, never a grant.
func TestAzureDecision_HostConfigTrustChecks(t *testing.T) {
	t.Run("group and other writable file", func(t *testing.T) {
		h := newAzureHost(t)
		h.apply(t, azureStageable)
		if err := os.Chmod(h.config, 0o666); err != nil {
			t.Fatal(err)
		}

		if _, err := azureDryRunEngine().DryRun(Options{Agent: "claude"}); err == nil {
			t.Fatal("DryRun trusted a world-writable host config")
		} else if !strings.Contains(err.Error(), h.config) {
			t.Errorf("error does not name %q: %v", h.config, err)
		}
		eng, _ := azureAuditEngine(t)
		if _, err := eng.Audit(Options{Agent: "claude"}); err == nil {
			t.Fatal("Audit trusted a world-writable host config")
		}
	})

	t.Run("config inside the workspace", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not on PATH")
		}
		home := t.TempDir()
		work := filepath.Join(home, "work")
		if err := os.Mkdir(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", work, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		repo, err := filepath.EvalSymlinks(work)
		if err != nil {
			t.Fatal(err)
		}
		cfgHome := filepath.Join(repo, "cfg")
		config := filepath.Join(cfgHome, "cenci", "config.json")
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Chdir(repo)
		dryRunWithCallLog(t)
		writeAzureCreds(t, home)
		writeSandboxConfig(t, repo, `{"sandbox":{"azure":true}}`)
		writeFile(t, config, `{"sandboxAzure":{"repositories":["`+repo+`"],"deniedRepositories":[]}}`)

		if _, err := azureDryRunEngine().DryRun(Options{Agent: "claude"}); err == nil {
			t.Fatal("DryRun trusted a host config that lives inside the workspace")
		} else if !strings.Contains(err.Error(), config) {
			t.Errorf("error does not name %q: %v", config, err)
		}
		eng, _ := azureAuditEngine(t)
		if _, err := eng.Audit(Options{Agent: "claude"}); err == nil {
			t.Fatal("Audit trusted a host config that lives inside the workspace")
		}
	})
}

// TestAzureDecision_OutsideRepoScope_IsNotRequestedWithoutReadingTheHostConfig
// is P22: `sandbox.azure` lives in a repository's own config, so outside repo
// scope there is no request and nothing is read — a malformed host block cannot
// fail a launch that has nothing to decide.
func TestAzureDecision_OutsideRepoScope_IsNotRequestedWithoutReadingTheHostConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cwd := t.TempDir()
	t.Chdir(cwd)
	dryRunWithCallLog(t)
	writeAzureCreds(t, home)
	writeSandboxConfig(t, cwd, `{"sandbox":{"azure":true}}`)
	writeFile(t, filepath.Join(home, ".config", "cenci", "config.json"), `{"sandboxAzure":"garbage"}`)

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun outside repo scope: %v", err)
	}
	if plan.Posture.Scope == "repo" {
		t.Fatalf("the fixture is meant to be outside repo scope, got scope %q", plan.Posture.Scope)
	}
	requireDecision(t, "DryRun", plan.Posture.AzureCredentials, false, "not-requested")
	requireNoAzureMounts(t, plan.CreateArgv)

	eng, _ := azureAuditEngine(t)
	posture, err := eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit outside repo scope: %v", err)
	}
	requireDecision(t, "Audit", posture.AzureCredentials, false, "not-requested")
}

// TestAzureDecision_AuditResolvesTheBaseTagItsEngineLacks is Q7: the audit
// engine has no BaseTag, so without a best-effort resolution a correctly built
// image would read unverifiable in audit while a launch stages it. Audit then
// reports what launch stages; an engine with no runtime still classifies
// unverifiable and never executes anything.
func TestAzureDecision_AuditResolvesTheBaseTagItsEngineLacks(t *testing.T) {
	t.Run("a runtime and the asset directory resolve the tag", func(t *testing.T) {
		h := newAzureHost(t)
		assets := writeAssetFixture(t)
		t.Setenv("CENCI_SANDBOX_ASSETS", assets)
		tag, err := BaseTag(assets)
		if err != nil {
			t.Fatal(err)
		}
		h.apply(t, azureScenario{request: true, grant: true, repoImage: true, labels: azureLabels("present", tag)})

		eng, _ := auditEngineWithFakeRuntime(t)
		posture, err := eng.Audit(Options{Agent: "claude"})
		if err != nil {
			t.Fatalf("Audit: %v", err)
		}
		requireDecision(t, "Audit", posture.AzureCredentials, true, "staged")

		t.Setenv("FAKE_IMAGE_LABELS", azureLabels("present", "000000000000"))
		posture, err = eng.Audit(Options{Agent: "claude"})
		if err != nil {
			t.Fatalf("Audit (other base version): %v", err)
		}
		requireDecision(t, "Audit with another base version", posture.AzureCredentials, false, "capability-stale")
	})

	t.Run("an engine with no runtime is unverifiable and runs nothing", func(t *testing.T) {
		h := newAzureHost(t)
		h.apply(t, azureStageable)

		posture, err := auditEngine().Audit(Options{Agent: "claude"})
		if err != nil {
			t.Fatalf("Audit: %v", err)
		}
		requireDecision(t, "Audit", posture.AzureCredentials, false, "capability-unverifiable")
		if calls := readCallLog(t, h.callLog); len(calls) != 0 {
			t.Errorf("a runtime-less audit called the runtime: %q", calls)
		}
	})
}

// TestRepoAzureConfig_OffStates covers every input that must resolve to a
// safe off without an error: no config file, no sandbox object, no azure
// key, and an explicit false. RepoAzureConfig stays the tool request (P36).
func TestRepoAzureConfig_OffStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string // "" means write no config file at all
	}{
		{"no config file", ""},
		{"no sandbox object", `{"configVersion":"1.0.0"}`},
		{"no azure key", `{"sandbox":{"dind":true}}`},
		{"explicit false", `{"sandbox":{"azure":false}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			if tc.body != "" {
				writeSandboxConfig(t, repo, tc.body)
			}
			on, err := RepoAzureConfig(repo)
			if err != nil {
				t.Fatalf("RepoAzureConfig: %v", err)
			}
			if on {
				t.Error("RepoAzureConfig = true, want false")
			}
		})
	}
}

// TestRepoAzureConfig_AgreesWithTheSetupToolRequest cross-checks the launcher
// against setupdefaults (#1808): both read the same `sandbox.azure` request, and
// setup keeps that request apart from host consent and from resolved access,
// both of which stay off with a reported limitation.
//
// With the host grant in place (#1803) the launcher agrees with setup beyond the
// request: without a host grant a requested capability is still not staged, so
// the launcher's decision is no-grant exactly where setup reports consent and
// access off, and not-requested where nothing was requested.
func TestRepoAzureConfig_AgreesWithTheSetupToolRequest(t *testing.T) {
	for _, tc := range []struct {
		name        string
		body        string // "" means write no config file at all
		request     bool
		launcherErr bool // a malformed value is a hard error at launch, a blocking diagnostic in setup
	}{
		{"no config file", "", false, false},
		{"empty object", `{}`, false, false},
		{"explicit false", `{"sandbox":{"azure":false}}`, false, false},
		{"explicit true", `{"sandbox":{"azure":true}}`, true, false},
		{"malformed value", `{"sandbox":{"azure":1}}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newAuditTestRepo(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			t.Chdir(repo)
			in := setupdefaults.Inputs{
				Host:     []byte(`{}`),
				RepoName: "Owner/Repo",
				Facts:    setupdefaults.Facts{OS: setupdefaults.OSLinux, Docker: true, Sysbox: true},
			}
			if tc.body != "" {
				writeSandboxConfig(t, repo, tc.body)
				in.Repo = []byte(tc.body)
			}
			resolution := setupdefaults.Resolve(in)
			got := resolution.Sandbox

			if resolution.Blocked() != tc.launcherErr {
				t.Errorf("setup Blocked() = %v, want %v: a malformed value blocks setup exactly when it is a hard error at launch",
					resolution.Blocked(), tc.launcherErr)
			}
			if got.Azure.Value != tc.request {
				t.Errorf("setup records the tool request as %v, want %v", got.Azure.Value, tc.request)
			}
			if got.AzureConsent.Value || got.AzureEffective.Value {
				t.Errorf("host consent %+v and resolved access %+v must stay off", got.AzureConsent, got.AzureEffective)
			}
			if tc.request && got.AzureEffective.Note == "" {
				t.Error("a requested capability that stays off must report the limitation")
			}

			on, err := RepoAzureConfig(repo)
			if tc.launcherErr {
				if err == nil {
					t.Fatal("RepoAzureConfig accepted a malformed value; want a hard error")
				}
				if _, err := auditEngine().Audit(Options{Agent: "claude"}); err == nil {
					t.Fatal("Audit accepted a malformed value; want a hard error")
				}
				return
			}
			if err != nil {
				t.Fatalf("RepoAzureConfig: %v", err)
			}
			if on != got.Azure.Value {
				t.Errorf("RepoAzureConfig = %v, setup's tool request = %v: they must agree", on, got.Azure.Value)
			}

			posture, err := auditEngine().Audit(Options{Agent: "claude"})
			if err != nil {
				t.Fatalf("Audit: %v", err)
			}
			wantReason := "not-requested"
			if tc.request {
				wantReason = "no-grant"
			}
			requireDecision(t, "launcher decision", posture.AzureCredentials, got.AzureEffective.Value, wantReason)
		})
	}
}

// TestAudit_AzureCredentialSource_ProbedAlwaysStagedOnlyWhenGrantedOnASupportedImage
// pins the audit view of #1080 under the host grant (#1803): the azure
// credential source is always reported with its resolved host path (an operator
// can see where cenci looks even in a repo that never asked), Present tracks the
// host file, and Staged flips only once the repository requests Azure, the host
// grants it and the image provides the CLI.
func TestAudit_AzureCredentialSource_ProbedAlwaysStagedOnlyWhenGrantedOnASupportedImage(t *testing.T) {
	h := newAzureHost(t)
	if err := os.RemoveAll(filepath.Join(h.home, ".azure")); err != nil {
		t.Fatal(err)
	}
	eng, _ := azureAuditEngine(t)

	posture, err := eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit (no azure creds): %v", err)
	}
	src := findCredentialSource(posture.CredentialSources, CredentialTypeAzure)
	if src == nil {
		t.Fatalf("expected an azure credentialSources entry, got %+v", posture.CredentialSources)
	}
	wantPath := filepath.Join(h.home, ".azure", "azureProfile.json")
	if src.HostPath != wantPath {
		t.Errorf("azure credential source HostPath = %q, want %q", src.HostPath, wantPath)
	}
	if src.Present || src.Staged {
		t.Errorf("azure credential source Present/Staged = %v/%v with no host creds, want false/false", src.Present, src.Staged)
	}

	// Host creds present, but nothing requested: visible to the probe,
	// deliberately NOT staged.
	writeAzureCreds(t, h.home)
	posture, err = eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit (creds, no request): %v", err)
	}
	src = findCredentialSource(posture.CredentialSources, CredentialTypeAzure)
	if src == nil || !src.Present {
		t.Fatalf("expected a present azure credentialSources entry, got %+v", posture.CredentialSources)
	}
	if src.Staged {
		t.Error("azure credential source Staged = true without a request, want false")
	}

	// The repository's request alone — the old opt-in — stages nothing.
	h.apply(t, azureScenario{request: true, repoImage: true, labels: azureLabels("present", azureTestBaseTag)})
	posture, err = eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit (creds + request): %v", err)
	}
	src = findCredentialSource(posture.CredentialSources, CredentialTypeAzure)
	if src == nil || src.Staged {
		t.Fatalf("expected a not-staged azure credentialSources entry after the request alone, got %+v", src)
	}

	h.apply(t, azureStageable)
	posture, err = eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit (creds + request + grant): %v", err)
	}
	src = findCredentialSource(posture.CredentialSources, CredentialTypeAzure)
	if src == nil || !src.Staged {
		t.Fatalf("expected a staged azure credentialSources entry after the grant, got %+v", posture.CredentialSources)
	}
}

// TestAudit_AzureMounts_ClassifiedAndReadOnly pins that every staged Azure
// file classifies as MountKindAzureCreds — never the MountKindUnknown drift
// sentinel — and crosses the boundary read-only, per sandbox/AGENTS.md's
// bind-mount rule. The repository is granted and its image provides the CLI,
// so staging happens at all (P33): the audit lists the mounts and the create
// argv binds each one with `:ro`.
func TestAudit_AzureMounts_ClassifiedAndReadOnly(t *testing.T) {
	h := newAzureHost(t)
	h.apply(t, azureStageable)
	eng, _ := azureAuditEngine(t)

	posture, err := eng.Audit(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	requireDecision(t, "Audit", posture.AzureCredentials, true, "staged")

	staged := 0
	for _, m := range posture.Mounts {
		if !strings.HasPrefix(m.Destination, azureCredsStageDir) {
			continue
		}
		staged++
		if m.Kind != MountKindAzureCreds {
			t.Errorf("Azure mount %q classified as %q, want %q", m.Destination, m.Kind, MountKindAzureCreds)
		}
		if !m.ReadOnly {
			t.Errorf("Azure credential mount %q must be read-only, got %+v", m.Destination, m)
		}
	}
	if staged != len(azureCredFiles) {
		t.Errorf("staged %d Azure mounts, want %d (%v)", staged, len(azureCredFiles), azureCredFiles)
	}

	plan, err := azureDryRunEngine().DryRun(Options{Agent: "claude"})
	if err != nil {
		t.Fatalf("DryRun: %v", err)
	}
	requireDecision(t, "DryRun", plan.Posture.AzureCredentials, true, "staged")
	argvMounts := 0
	for i, a := range plan.CreateArgv {
		if !strings.Contains(a, azureCredsStageDir) {
			continue
		}
		argvMounts++
		if i == 0 || plan.CreateArgv[i-1] != "-v" || !strings.HasSuffix(a, ":ro") {
			t.Errorf("Azure staging argument %q must be a `-v` bind ending in :ro", a)
		}
	}
	if argvMounts != len(azureCredFiles) {
		t.Errorf("create argv stages %d Azure mounts, want %d", argvMounts, len(azureCredFiles))
	}
}
