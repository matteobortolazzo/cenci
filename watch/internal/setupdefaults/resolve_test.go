package setupdefaults_test

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/up"
)

// Every test goes through Resolve with fixtures held as Go literals. The
// package reads no file, so no fixture touches the disk, except the disagreement
// tests, which write a host config for the real dispatch loader to read.

const repoName = "Owner/Repo"

func b(s string) []byte { return []byte(s) }

var detectedGates = []string{"make build", "make test"}

// fresh is a host that has not enrolled the repository yet: both configs are
// empty objects, Herdr is present and gates were detected.
func fresh() setupdefaults.Inputs {
	return setupdefaults.Inputs{
		Repo:      b(`{}`),
		Host:      b(`{}`),
		RepoName:  repoName,
		Facts:     setupdefaults.Facts{OS: setupdefaults.OSLinux, Herdr: true},
		Detection: setupdefaults.Detection{Gates: detectedGates},
	}
}

// entry renders a host config with one enrollment for repoName; fields are the
// extra JSON members, without a leading comma.
func entry(fields string) []byte {
	if fields != "" {
		fields = "," + fields
	}
	return b(`{"dispatch":{"repos":[{"repo":"` + repoName + `"` + fields + `}]}}`)
}

func noFacts() setupdefaults.Facts {
	return setupdefaults.Facts{OS: setupdefaults.OSLinux}
}

func allFacts() setupdefaults.Facts {
	return setupdefaults.Facts{
		OS: setupdefaults.OSLinux, Herdr: true, SwiftBarPlugin: true, Sysbox: true,
		Docker: true, DindTrigger: true,
		// A present Dockerfile is the fact a wrongly honoured value would show in:
		// it must never move a permission.
		Dockerfile: setupdefaults.DockerfilePresent,
		RepoPolicy: setupdefaults.RepoPolicy{Lean: true, AutomergeEligible: true},
	}
}

func resolve(in setupdefaults.Inputs) setupdefaults.Resolution { return setupdefaults.Resolve(in) }

func intPtr(n int) *int { return &n }

func find(r setupdefaults.Resolution, code setupdefaults.DiagnosticCode, key string) (setupdefaults.Diagnostic, bool) {
	for _, d := range r.Diagnostics {
		if d.Code == code && d.Key == key {
			return d, true
		}
	}
	return setupdefaults.Diagnostic{}, false
}

func requireBlocking(t *testing.T, r setupdefaults.Resolution, code setupdefaults.DiagnosticCode, key string) {
	t.Helper()
	d, ok := find(r, code, key)
	if !ok {
		t.Fatalf("no %q diagnostic for key %q; got %+v", code, key, r.Diagnostics)
	}
	if !d.Blocking {
		t.Fatalf("diagnostic %q for %q must block apply", code, key)
	}
	if !r.Blocked() {
		t.Fatal("Blocked() = false with a blocking diagnostic")
	}
}

func requireNotBlocked(t *testing.T, r setupdefaults.Resolution) {
	t.Helper()
	if r.Blocked() {
		t.Fatalf("unexpected blocking diagnostics: %+v", r.Diagnostics)
	}
}

func requireSetting[T comparable](t *testing.T, name string, got setupdefaults.Setting[T], value T, source setupdefaults.Source) {
	t.Helper()
	if got.Value != value || got.Source != source {
		t.Fatalf("%s = {%v, %s}, want {%v, %s}", name, got.Value, got.Source, value, source)
	}
}

func tableRow(t *testing.T, key string) setupdefaults.Row {
	t.Helper()
	for _, row := range setupdefaults.Table() {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("default table has no row %q", key)
	return setupdefaults.Row{}
}

// -- AC 1: the recommended path ----------------------------------------------

func TestFreshEnrolledHost_ResolvesToTheRecommendedPath(t *testing.T) {
	r := resolve(fresh())

	requireSetting(t, "runtime", r.Runtime, setupdefaults.RuntimeHerdr, setupdefaults.SourceDefault)
	if !r.Runtime.Verified {
		t.Error("runtime herdr with Herdr present must be Verified")
	}
	requireSetting(t, "sandbox launch", r.Sandbox.Launch, true, setupdefaults.SourceDefault)
	requireSetting(t, "agent", r.Agent, setupdefaults.AgentClaude, setupdefaults.SourceDefault)
	requireSetting(t, "plan agent", r.PlanAgent, setupdefaults.AgentInherit, setupdefaults.SourceDefault)
	requireSetting(t, "implement agent", r.ImplementAgent, setupdefaults.AgentInherit, setupdefaults.SourceDefault)
	requireSetting(t, "mode", r.Mode, setupdefaults.ModePROnly, setupdefaults.SourceDefault)
	requireSetting(t, "fleet automerge", r.Automerge, false, setupdefaults.SourceDefault)
	requireSetting(t, "role", r.Role, setupdefaults.RoleRunner, setupdefaults.SourceDefault)
	if r.Enrolled || !r.ProposeEnroll {
		t.Errorf("a fresh host is not enrolled yet and proposes enrollment, got enrolled=%v propose=%v", r.Enrolled, r.ProposeEnroll)
	}
	if r.Gates.Source != setupdefaults.SourceDetected || !reflect.DeepEqual(r.Gates.Value, detectedGates) {
		t.Errorf("gates = %+v, want the detected gates %v", r.Gates, detectedGates)
	}
	requireNotBlocked(t, r)
	if len(r.Diagnostics) != 0 {
		t.Errorf("a fresh host has nothing to report, got %+v", r.Diagnostics)
	}
}

// requirePopulated guards the equality tests below against passing on an empty
// resolution: two empty values are always equal.
func requirePopulated(t *testing.T, r setupdefaults.Resolution) {
	t.Helper()
	if r.Mode.Source == "" || r.TicketGrants != setupdefaults.TicketGrantRequired || r.PRChecks != setupdefaults.PRChecksRequired {
		t.Fatal("the resolution is empty: no mode source and no fixed per-ticket and PR-check requirements")
	}
}

func TestAbsentConfigFilesResolveLikeEmptyObjects(t *testing.T) {
	absent := fresh()
	absent.Repo, absent.Host = nil, nil
	requirePopulated(t, resolve(absent))
	if got, want := resolve(absent), resolve(fresh()); !reflect.DeepEqual(got, want) {
		t.Fatalf("absent files differ from empty objects:\n got %+v\nwant %+v", got, want)
	}
}

func TestExistingGatesWinOverDetectedGates(t *testing.T) {
	in := fresh()
	in.Repo = b(`{"gateCommand":"make gate","testCommand":"make test-all"}`)
	r := resolve(in)
	if r.Gates.Source != setupdefaults.SourceExisting {
		t.Fatalf("gates source = %s, want existing", r.Gates.Source)
	}
	if !reflect.DeepEqual(r.Gates.Value, []string{"make gate", "make test-all"}) {
		t.Fatalf("gates = %v, want the existing commands only, in key order gate then test", r.Gates.Value)
	}
}

func TestCodexPlanningOnlyWhenRequested(t *testing.T) {
	r := resolve(fresh())
	if r.PlanAgent.Value == setupdefaults.AgentCodex || r.ImplementAgent.Value == setupdefaults.AgentCodex {
		t.Fatalf("codex must never be recommended unprompted, got plan=%s implement=%s", r.PlanAgent.Value, r.ImplementAgent.Value)
	}

	in := fresh()
	in.Overrides.PlanAgent = setupdefaults.AgentCodex
	r = resolve(in)
	requireSetting(t, "plan agent", r.PlanAgent, setupdefaults.AgentCodex, setupdefaults.SourceExplicit)
	requireSetting(t, "agent", r.Agent, setupdefaults.AgentClaude, setupdefaults.SourceDefault)
	requireSetting(t, "implement agent", r.ImplementAgent, setupdefaults.AgentInherit, setupdefaults.SourceDefault)
}

func TestRuntime_HerdrAbsentFallsBackToTmux(t *testing.T) {
	in := fresh()
	in.Facts.Herdr = false
	r := resolve(in)
	requireSetting(t, "runtime", r.Runtime, setupdefaults.RuntimeTmux, setupdefaults.SourceDefault)
	if r.Runtime.Verified {
		t.Error("the tmux fallback must not be marked Verified: the recommended runtime could not be verified")
	}
	requireNotBlocked(t, r)
}

func TestDarwin_SandboxStaysOnAndDockerInDockerIsOff(t *testing.T) {
	in := fresh()
	in.Repo = b(`{"sandbox":{"dind":true}}`)
	in.Facts = setupdefaults.Facts{OS: setupdefaults.OSDarwin, Herdr: true, Sysbox: true, Docker: true, DindTrigger: true}
	r := resolve(in)

	requireSetting(t, "sandbox launch", r.Sandbox.Launch, true, setupdefaults.SourceDefault)
	// The repository's request is kept as written, so a Mac never proposes to
	// rewrite a committed true; only the effective value is off.
	requireSetting(t, "dind requested", r.Sandbox.DindRequested, true, setupdefaults.SourceExisting)
	if r.Sandbox.DindEffective.Value {
		t.Fatal("dind must be off on darwin even with a trigger, an existing true and a sysbox claim")
	}
	if r.Sandbox.DindEffective.Note == "" {
		t.Error("the darwin result must say why dind is off")
	}
	// Grants echo what the configuration grants, so detection never moves them;
	// the host-effective capability above is the narrower value.
	requireSetting(t, "privileged grant", r.Grants.PrivilegedContainers, true, setupdefaults.SourceExisting)
	requireNotBlocked(t, r)
}

func TestLinux_DindIsOnlyEffectiveWhenRequestedAndSysboxAndDockerAreVerified(t *testing.T) {
	cases := []struct {
		name      string
		repo      string
		sysbox    bool
		docker    bool
		trigger   bool
		requested bool
		effective bool
	}{
		{"requested and verified", `{"sandbox":{"dind":true}}`, true, true, false, true, true},
		{"requested but sysbox unverifiable", `{"sandbox":{"dind":true}}`, false, true, false, true, false},
		{"requested and sysbox registered but docker unverifiable", `{"sandbox":{"dind":true}}`, true, false, false, true, false},
		{"trigger alone never turns it on", `{}`, true, true, true, false, false},
		{"explicit false stays off", `{"sandbox":{"dind":false}}`, true, true, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := fresh()
			in.Repo = b(tc.repo)
			in.Facts.Sysbox, in.Facts.Docker, in.Facts.DindTrigger = tc.sysbox, tc.docker, tc.trigger
			r := resolve(in)
			if r.Sandbox.DindRequested.Value != tc.requested {
				t.Errorf("requested = %v, want %v", r.Sandbox.DindRequested.Value, tc.requested)
			}
			if r.Sandbox.DindEffective.Value != tc.effective {
				t.Errorf("effective = %v, want %v", r.Sandbox.DindEffective.Value, tc.effective)
			}
			if tc.effective && !r.Sandbox.DindEffective.Verified {
				t.Error("an effective dind must be Verified")
			}
			if tc.requested && !tc.effective && (r.Sandbox.DindEffective.Verified || r.Sandbox.DindEffective.Note == "") {
				t.Errorf("a requested dind that stays off must be unverified and say why, got %+v", r.Sandbox.DindEffective)
			}
		})
	}
}

func TestSwiftBarObserverHostResolvesToUnenrolled(t *testing.T) {
	in := fresh()
	in.Facts.SwiftBarPlugin = true
	r := resolve(in)
	requireSetting(t, "role", r.Role, setupdefaults.RoleObserver, setupdefaults.SourceDetected)
	if r.Enrolled || r.ProposeEnroll {
		t.Errorf("an observer is unenrolled and proposes no enrollment, got enrolled=%v propose=%v", r.Enrolled, r.ProposeEnroll)
	}
	if r.Activation.Loop.Value || r.Sandbox.DindEffective.Value {
		t.Error("an observer must have activation and dind off")
	}

	t.Run("an explicit enroll input makes it a runner", func(t *testing.T) {
		in := in
		in.Overrides.Enroll = true
		r := resolve(in)
		requireSetting(t, "role", r.Role, setupdefaults.RoleRunner, setupdefaults.SourceExplicit)
		if !r.ProposeEnroll {
			t.Error("an explicit enroll must propose enrollment")
		}
	})
	t.Run("an existing enrollment is never an observer", func(t *testing.T) {
		in := in
		in.Host = entry(`"mode":"pr-only"`)
		r := resolve(in)
		if r.Role.Value != setupdefaults.RoleRunner || !r.Enrolled {
			t.Errorf("enrolled host got role %q enrolled=%v", r.Role.Value, r.Enrolled)
		}
	})
}

// permissions renders the fields that carry authority, as value and source only:
// detection may legitimately change a Verified flag or a note.
func permissions(r setupdefaults.Resolution) string {
	vs := func(name string, value any, source setupdefaults.Source) string {
		return fmt.Sprintf("%s=%v/%s", name, value, source)
	}
	return strings.Join([]string{
		vs("mode", r.Mode.Value, r.Mode.Source),
		vs("loop", r.Activation.Loop.Value, r.Activation.Loop.Source),
		vs("cloud", r.Grants.CloudAccess.Value, r.Grants.CloudAccess.Source),
		vs("azure-consent", r.Sandbox.AzureConsent.Value, r.Sandbox.AzureConsent.Source),
		vs("azure-access", r.Sandbox.AzureEffective.Value, r.Sandbox.AzureEffective.Source),
		vs("privileged", r.Grants.PrivilegedContainers.Value, r.Grants.PrivilegedContainers.Source),
		vs("credentials", r.Grants.SharedCredentials.Value, r.Grants.SharedCredentials.Source),
		vs("plugins", r.Grants.ExternalPlugins.Value, r.Grants.ExternalPlugins.Source),
		vs("writes", r.Grants.UnattendedWrites.Value, r.Grants.UnattendedWrites.Source),
		vs("trust", r.Grants.BroaderTrust.Value, r.Grants.BroaderTrust.Source),
		vs("automerge", r.Automerge.Value, r.Automerge.Source),
		vs("refine-automerge", r.Refinement.Automerge.Value, r.Refinement.Automerge.Source),
		vs("refine-confirm", r.Refinement.ConfirmBeforeApply.Value, r.Refinement.ConfirmBeforeApply.Source),
		vs("ticket", r.TicketGrants, ""),
		vs("checks", r.PRChecks, ""),
	}, "\n")
}

func TestDetectionAloneNeverChangesAPermission(t *testing.T) {
	scenarios := map[string]struct {
		setup    func(*setupdefaults.Inputs)
		wantMode string
	}{
		"fresh host":                  {func(*setupdefaults.Inputs) {}, setupdefaults.ModePROnly},
		"existing mode off":           {func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"off"`) }, setupdefaults.ModeOff},
		"existing pr-only":            {func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only"`) }, setupdefaults.ModePROnly},
		"existing grants":             {func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":{"azure":true,"dind":true}}`) }, setupdefaults.ModePROnly},
		"existing automerge disabled": {func(in *setupdefaults.Inputs) { in.Host = b(`{"automerge":{"enabled":false}}`) }, setupdefaults.ModePROnly},
	}
	for name, sc := range scenarios {
		t.Run(name, func(t *testing.T) {
			none, all := fresh(), fresh()
			sc.setup(&none)
			sc.setup(&all)
			none.Facts, none.Detection = noFacts(), setupdefaults.Detection{}
			all.Facts = allFacts()

			noneRes, allRes := resolve(none), resolve(all)
			if noneRes.Mode.Value != sc.wantMode || allRes.Mode.Value != sc.wantMode {
				t.Fatalf("mode = %q without facts and %q with all facts, want %q in both", noneRes.Mode.Value, allRes.Mode.Value, sc.wantMode)
			}
			if got, want := permissions(allRes), permissions(noneRes); got != want {
				t.Fatalf("detection changed a permission:\n--- no facts\n%s\n--- all facts\n%s", want, got)
			}
		})
	}
}

func TestEligibleAutomergeIsNeverDerived(t *testing.T) {
	in := fresh()
	in.Facts = allFacts()
	r := resolve(in)
	if r.Mode.Value != setupdefaults.ModePROnly || r.Automerge.Value {
		t.Fatalf("an eligible repository policy must not derive more than PR-only, got mode=%s automerge=%v", r.Mode.Value, r.Automerge.Value)
	}
	if !r.RepoPolicy.AutomergeEligible {
		t.Error("the repository policy fact is echoed as passed in")
	}

	in.Overrides.Mode = setupdefaults.ModeEligibleAutomerge
	r = resolve(in)
	requireSetting(t, "mode", r.Mode, setupdefaults.ModeEligibleAutomerge, setupdefaults.SourceExplicit)
	requireSetting(t, "fleet automerge", r.Automerge, false, setupdefaults.SourceDefault)
}

func TestInvalidExplicitModeBlocksAndFailsClosed(t *testing.T) {
	in := fresh()
	in.Overrides.Mode = "yolo"
	r := resolve(in)
	requireBlocking(t, r, setupdefaults.DiagInvalidInput, "mode")
	if r.Mode.Value != setupdefaults.ModeOff {
		t.Fatalf("mode = %q, want off", r.Mode.Value)
	}
}

// -- Named disagreements between the recommendation and today's consumers -----
//
// Each test pins the current consumer value from the consumer itself where it
// can be imported, so a change on either side fails here and cannot be
// inherited by #1809 unnoticed.

func TestDisagreement_Mode(t *testing.T) {
	// Index.For answers legacy for a repository with no enrollment, and the
	// autonomy setup prompt (watch/autonomy_cmd.go) falls from that invalid
	// setup mode to its own default, off.
	if got := localmode.Index(nil).For(repoName).Mode; got != localmode.Legacy {
		t.Fatalf("consumer default for an unenrolled repository is now %q: update this test and the resolver", got)
	}
	autonomyPromptDefault := localmode.Off

	r := resolve(fresh())
	requireSetting(t, "mode", r.Mode, setupdefaults.ModePROnly, setupdefaults.SourceDefault)
	if r.Mode.Value == autonomyPromptDefault || r.Mode.Value == localmode.Legacy {
		t.Fatal("the recommendation no longer disagrees with the current consumers: remove this test deliberately")
	}
}

func TestDisagreement_Session(t *testing.T) {
	// dispatch skips an enrollment with no session: it has no fallback.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, entry(`"mode":"pr-only"`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 1 || cfg.Repos[0].Session != "" {
		t.Fatalf("dispatch no longer leaves a missing session empty: %+v", cfg.Repos)
	}

	r := resolve(fresh())
	requireSetting(t, "session", r.Session, up.SessionName, setupdefaults.SourceDefault)
}

func TestDisagreement_RepoCapacity(t *testing.T) {
	// The autonomy setup prompt offers the host cap as the repository
	// capacity (watch/autonomy_cmd.go), so a confirmed prompt records a repo
	// ceiling. The documented default is no repository ceiling at all.
	if capacity.DefaultMachineCap != 3 || dispatch.DefaultConfig().ConcurrencyCap != capacity.DefaultMachineCap {
		t.Fatalf("the host cap default moved: capacity=%d dispatch=%d", capacity.DefaultMachineCap, dispatch.DefaultConfig().ConcurrencyCap)
	}

	r := resolve(fresh())
	requireSetting(t, "host capacity", r.HostCapacity, capacity.DefaultMachineCap, setupdefaults.SourceDefault)
	if r.RepoCapacity.Value != nil || r.RepoCapacity.Source != setupdefaults.SourceDefault {
		t.Fatalf("repo capacity = %+v, want no ceiling from the default", r.RepoCapacity)
	}
}

func TestDisagreement_SandboxDind(t *testing.T) {
	// Question 9b of the configure interview defaults to yes when a
	// Testcontainers or Docker SDK trigger was detected
	// (flow/skills/configure/phases/runtime-ci-sandbox-questions.md). The
	// resolver never turns nested Docker on from a trigger: it is a privileged
	// container that needs deliberate consent.
	in := fresh()
	in.Facts.Docker, in.Facts.Sysbox, in.Facts.DindTrigger = true, true, true
	r := resolve(in)
	requireSetting(t, "dind requested", r.Sandbox.DindRequested, false, setupdefaults.SourceDefault)
	if r.Sandbox.DindEffective.Value {
		t.Fatal("a detected trigger must not turn dind on")
	}
}

func TestDocDifference_SandboxDind(t *testing.T) {
	// docs/configuration-defaults.md lists the sandbox.dind default as true when
	// a trigger is detected, while its own Disposition cell says proposed only
	// with explicit consent and fail-closed. The resolver follows the settled
	// rule, so the documented default row is false.
	if row := tableRow(t, "sandbox.dind"); row.Default != "false" {
		t.Fatalf("sandbox.dind default = %q, want false", row.Default)
	}
}

func TestDocDifference_SessionDefault(t *testing.T) {
	// docs/configuration-defaults.md says repos[].session is required with no
	// fallback. That is dispatch's reading; the enrollment step (autonomy setup,
	// via up.SessionName) fills cenci when the entry has none, and a blank value
	// is treated the same way. The resolver recommends what enrollment records.
	in := fresh()
	in.Host = entry(`"session":"   "`)
	r := resolve(in)
	requireSetting(t, "session", r.Session, up.SessionName, setupdefaults.SourceDefault)
	if row := tableRow(t, "dispatch.repos[].session"); row.Default != up.SessionName {
		t.Fatalf("session row default = %q, want %q", row.Default, up.SessionName)
	}
}

func TestDisagreement_AgentChain(t *testing.T) {
	// dispatch reads dispatch.defaultAgent only and never the host run config's
	// top-level defaultAgent; the resolver's client chain includes it.
	host := b(`{"defaultAgent":"codex"}`)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, host, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := dispatch.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultAgent != setupdefaults.AgentClaude {
		t.Fatalf("dispatch now reads the host defaultAgent (%q): update this test and the resolver", cfg.DefaultAgent)
	}

	in := fresh()
	in.Host = host
	requireSetting(t, "agent", resolve(in).Agent, setupdefaults.AgentCodex, setupdefaults.SourceExisting)
}

func TestConstantsMatchLocalmode(t *testing.T) {
	pairs := [][2]string{
		{setupdefaults.ModeLegacy, localmode.Legacy},
		{setupdefaults.ModeOff, localmode.Off},
		{setupdefaults.ModePROnly, localmode.PROnly},
		{setupdefaults.ModeEligibleAutomerge, localmode.EligibleAutomerge},
	}
	for _, p := range pairs {
		if p[0] != p[1] {
			t.Errorf("setupdefaults mode %q drifted from localmode %q", p[0], p[1])
		}
	}
}

// -- AC 2: values come from existing preferences or the documented default ----

func TestDerivedValues_AbsentExistingExplicit(t *testing.T) {
	type check func(setupdefaults.Resolution) (string, setupdefaults.Source)
	runtime := func(r setupdefaults.Resolution) (string, setupdefaults.Source) {
		return r.Runtime.Value, r.Runtime.Source
	}
	session := func(r setupdefaults.Resolution) (string, setupdefaults.Source) {
		return r.Session.Value, r.Session.Source
	}
	model := func(r setupdefaults.Resolution) (string, setupdefaults.Source) { return r.Model.Value, r.Model.Source }
	client := func(r setupdefaults.Resolution) (string, setupdefaults.Source) { return r.Agent.Value, r.Agent.Source }
	components := func(r setupdefaults.Resolution) (string, setupdefaults.Source) {
		return strings.Join(r.Components.Value, ","), r.Components.Source
	}
	limits := func(r setupdefaults.Resolution) (string, setupdefaults.Source) {
		return r.AgentLimits.Value, r.AgentLimits.Source
	}

	cases := []struct {
		name  string
		read  check
		setup func(*setupdefaults.Inputs)
		want  string
		from  setupdefaults.Source
	}{
		{"runtime absent", runtime, func(*setupdefaults.Inputs) {}, "herdr", setupdefaults.SourceDefault},
		// There is no stored runtime preference: --backend is a run flag.
		{"runtime explicit", runtime, func(in *setupdefaults.Inputs) { in.Overrides.Runtime = setupdefaults.RuntimeTmux }, "tmux", setupdefaults.SourceExplicit},

		{"session absent", session, func(*setupdefaults.Inputs) {}, "cenci", setupdefaults.SourceDefault},
		{"session existing", session, func(in *setupdefaults.Inputs) { in.Host = entry(`"session":" work "`) }, "work", setupdefaults.SourceExisting},
		{"session explicit", session, func(in *setupdefaults.Inputs) {
			in.Host = entry(`"session":"work"`)
			in.Overrides.Session = "other"
		}, "other", setupdefaults.SourceExplicit},

		{"model absent", model, func(*setupdefaults.Inputs) {}, "", setupdefaults.SourceDefault},
		{"model existing dispatch", model, func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"model":"opus"}}`) }, "opus", setupdefaults.SourceExisting},
		{"model existing agent", model, func(in *setupdefaults.Inputs) { in.Host = b(`{"agents":{"claude":{"model":"sonnet"}}}`) }, "sonnet", setupdefaults.SourceExisting},
		{"model dispatch beats agent", model, func(in *setupdefaults.Inputs) {
			in.Host = b(`{"dispatch":{"model":"opus"},"agents":{"claude":{"model":"sonnet"}}}`)
		}, "opus", setupdefaults.SourceExisting},
		{"model explicit", model, func(in *setupdefaults.Inputs) {
			in.Host = b(`{"dispatch":{"model":"opus"}}`)
			in.Overrides.Model = "haiku"
		}, "haiku", setupdefaults.SourceExplicit},

		{"component absent", components, func(*setupdefaults.Inputs) {}, "cenci,cenci-watch", setupdefaults.SourceDefault},
		{"component existing", components, func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":{"plugins":["cenci-watch"]}}`) }, "cenci-watch", setupdefaults.SourceExisting},
		{"component explicit", components, func(in *setupdefaults.Inputs) {
			in.Repo = b(`{"sandbox":{"plugins":["cenci-watch"]}}`)
			in.Overrides.Components = []string{"cenci"}
		}, "cenci", setupdefaults.SourceExplicit},

		{"token budget absent", limits, func(*setupdefaults.Inputs) {}, "", setupdefaults.SourceDefault},
		{"token budget existing", limits, func(in *setupdefaults.Inputs) {
			in.Host = b(`{"dispatch":{"agentLimits":{ "claude": { "fiveHourTokens": 10 } }}}`)
		}, `{"claude":{"fiveHourTokens":10}}`, setupdefaults.SourceExisting},
		{"token budget explicit", limits, func(in *setupdefaults.Inputs) {
			in.Host = b(`{"dispatch":{"agentLimits":{"claude":{"fiveHourTokens":10}}}}`)
			in.Overrides.AgentLimits = `{"claude":{"fiveHourTokens":20}}`
		}, `{"claude":{"fiveHourTokens":20}}`, setupdefaults.SourceExplicit},

		{"client absent", client, func(*setupdefaults.Inputs) {}, "claude", setupdefaults.SourceDefault},
		{"client existing enrollment", client, func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","agent":"codex"`) }, "codex", setupdefaults.SourceExisting},
		{"client existing dispatch default", client, func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"defaultAgent":"codex"}}`) }, "codex", setupdefaults.SourceExisting},
		{"client existing host default", client, func(in *setupdefaults.Inputs) { in.Host = b(`{"defaultAgent":"codex"}`) }, "codex", setupdefaults.SourceExisting},
		{"client enrollment beats defaults", client, func(in *setupdefaults.Inputs) {
			in.Host = b(`{"defaultAgent":"codex","dispatch":{"defaultAgent":"codex","repos":[{"repo":"Owner/Repo","mode":"pr-only","agent":"claude"}]}}`)
		}, "claude", setupdefaults.SourceExisting},
		{"client explicit", client, func(in *setupdefaults.Inputs) {
			in.Host = entry(`"mode":"pr-only","agent":"claude"`)
			in.Overrides.Agent = setupdefaults.AgentCodex
		}, "codex", setupdefaults.SourceExplicit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := fresh()
			tc.setup(&in)
			r := resolve(in)
			got, from := tc.read(r)
			if got != tc.want || from != tc.from {
				t.Fatalf("got {%q, %s}, want {%q, %s}", got, from, tc.want, tc.from)
			}
			requireNotBlocked(t, r)
		})
	}
}

func TestComponentsAreSorted(t *testing.T) {
	in := fresh()
	in.Repo = b(`{"sandbox":{"plugins":["cenci-watch","cenci"]}}`)
	if got := resolve(in).Components.Value; !reflect.DeepEqual(got, []string{"cenci", "cenci-watch"}) {
		t.Fatalf("components = %v, want a sorted list", got)
	}
}

func TestExistingHostCapacityAndRepoCapacityArePreserved(t *testing.T) {
	in := fresh()
	in.Host = b(`{"dispatch":{"concurrencyCap":5,"repos":[{"repo":"Owner/Repo","mode":"pr-only","concurrencyCap":1}]}}`)
	r := resolve(in)
	requireSetting(t, "host capacity", r.HostCapacity, 5, setupdefaults.SourceExisting)
	if r.RepoCapacity.Value == nil || *r.RepoCapacity.Value != 1 || r.RepoCapacity.Source != setupdefaults.SourceExisting {
		t.Fatalf("repo capacity = %+v, want 1 from existing", r.RepoCapacity)
	}

	in.Overrides.RepoCapacity = intPtr(0)
	r = resolve(in)
	if r.RepoCapacity.Value == nil || *r.RepoCapacity.Value != 0 || r.RepoCapacity.Source != setupdefaults.SourceExplicit {
		t.Fatalf("an explicit cap of 0 (pause) must be kept, got %+v", r.RepoCapacity)
	}
}

func TestAdvancedOverridesAreExplicitInputsOnly(t *testing.T) {
	// A key with no config home must not be readable from either file.
	in := fresh()
	in.Repo = b(`{"runtime":"tmux","inheritHostPlugins":true,"noSandbox":true}`)
	in.Host = b(`{"runtime":"tmux","inheritHostPlugins":true,"noSandbox":true}`)
	r := resolve(in)
	requireSetting(t, "runtime", r.Runtime, setupdefaults.RuntimeHerdr, setupdefaults.SourceDefault)
	requireSetting(t, "external plugins", r.Grants.ExternalPlugins, false, setupdefaults.SourceDefault)
	requireSetting(t, "sandbox launch", r.Sandbox.Launch, true, setupdefaults.SourceDefault)

	in = fresh()
	in.Overrides.InheritHostPlugins = true
	in.Overrides.NoSandbox = true
	r = resolve(in)
	requireSetting(t, "external plugins", r.Grants.ExternalPlugins, true, setupdefaults.SourceExplicit)
	requireSetting(t, "sandbox launch", r.Sandbox.Launch, false, setupdefaults.SourceExplicit)
}

func TestHostPluginInheritanceIsAdvancedWithNoQuestion(t *testing.T) {
	row := tableRow(t, "inheritHostPlugins")
	if row.Scope != setupdefaults.ScopeExplicit || row.Disposition != setupdefaults.DispositionAdvanced || row.Default != "false" {
		t.Fatalf("inheritHostPlugins row = %+v, want an explicit advanced input defaulting to false", row)
	}
	if row.Prompted() {
		t.Error("inheritHostPlugins must have no default question")
	}
	for _, p := range setupdefaults.TargetPrompts() {
		if strings.Contains(strings.ToLower(p), "plugin") {
			t.Errorf("target prompt %q asks about plugins", p)
		}
	}
}

func TestTargetPromptsAreExactlyTheTwoDocumentedOnes(t *testing.T) {
	if got, want := setupdefaults.TargetPrompts(), []string{"Delivery choice", "Accept or cancel"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("TargetPrompts() = %v, want %v", got, want)
	}
}

func TestPromptedIsDerivedFromDisposition(t *testing.T) {
	table := setupdefaults.Table()
	if len(table) == 0 {
		t.Fatal("the default table is empty")
	}
	targets := map[string]bool{}
	for _, p := range setupdefaults.TargetPrompts() {
		targets[p] = true
	}
	for _, row := range table {
		if row.Disposition != setupdefaults.DispositionKeep && row.Prompted() {
			t.Errorf("%s is %s and must never be prompted", row.Key, row.Disposition)
		}
		if row.Prompted() && !targets[row.Prompt] {
			t.Errorf("%s is prompted by %q, which is not a target prompt", row.Key, row.Prompt)
		}
		if !row.Prompted() && row.Prompt != "" && row.Disposition != setupdefaults.DispositionKeep {
			t.Errorf("%s names prompt %q but is %s", row.Key, row.Prompt, row.Disposition)
		}
	}
	// The delivery choice is the one routine decision, and is prompted.
	if row := tableRow(t, "dispatch.repos[].mode"); !row.Prompted() || row.Prompt != "Delivery choice" {
		t.Errorf("the mode row must be the prompted delivery choice, got %+v", row)
	}
	for _, key := range []string{"dispatch.concurrencyCap", "dispatch.repos[].planAgent", "dispatch.repos[].implementAgent", "sandbox.azure", "sandbox.dind", "dispatch.model", "runtime"} {
		if row := tableRow(t, key); row.Prompted() {
			t.Errorf("%s must not be prompted", key)
		}
	}
}

// -- AC 3: independence, and no widening --------------------------------------

func TestPolicyActivationGrantsAndChecksResolveIndependently(t *testing.T) {
	base := fresh()
	baseRes := resolve(base)

	type view struct {
		policy, activation, grants, ticket, checks any
	}
	project := func(r setupdefaults.Resolution) view {
		return view{r.RepoPolicy, r.Activation, r.Grants, r.TicketGrants, r.PRChecks}
	}
	variants := []struct {
		name    string
		mutate  func(*setupdefaults.Inputs)
		changed string
	}{
		{"repository policy", func(in *setupdefaults.Inputs) {
			in.Facts.RepoPolicy = setupdefaults.RepoPolicy{Lean: true, AutomergeEligible: true}
		}, "policy"},
		{"local activation", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"loopEnabled":true}}`) }, "activation"},
		{"grants", func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":{"azure":true}}`) }, "grants"},
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			in := base
			v.mutate(&in)
			got, want := project(resolve(in)), project(baseRes)
			parts := map[string][2]any{
				"policy": {got.policy, want.policy}, "activation": {got.activation, want.activation},
				"grants": {got.grants, want.grants}, "ticket": {got.ticket, want.ticket}, "checks": {got.checks, want.checks},
			}
			for name, pair := range parts {
				differs := !reflect.DeepEqual(pair[0], pair[1])
				if differs != (name == v.changed) {
					t.Errorf("changing %s: field %q changed=%v", v.name, name, differs)
				}
			}
		})
	}

	// The per-ticket grant and the final checks cannot be switched off by any
	// combination of input.
	loud := fresh()
	loud.Facts = allFacts()
	loud.Repo = b(`{"sandbox":{"azure":true,"dind":true},"refinement":{"automerge":"eligible"}}`)
	loud.Host = entry(`"mode":"eligible-automerge"`)
	r := resolve(loud)
	if r.TicketGrants != setupdefaults.TicketGrantRequired || r.PRChecks != setupdefaults.PRChecksRequired {
		t.Fatalf("ticket grants = %q, checks = %q, want both required", r.TicketGrants, r.PRChecks)
	}
}

func TestGrantsAreNeverWiderThanExistingOrExplicit(t *testing.T) {
	type grant struct {
		category setupdefaults.GrantCategory
		read     func(setupdefaults.Grants) setupdefaults.Setting[bool]
		repo     string
		host     string
		explicit func(*setupdefaults.Overrides)
		off      string // a config that explicitly denies, for the existing-denial case
		key      string // the table key that carries the category
	}
	grants := []grant{
		{setupdefaults.GrantCloudAccess, func(g setupdefaults.Grants) setupdefaults.Setting[bool] { return g.CloudAccess },
			`{"sandbox":{"azure":true}}`, ``, nil, `{"sandbox":{"azure":false}}`, "sandbox.azure"},
		{setupdefaults.GrantPrivilegedContainers, func(g setupdefaults.Grants) setupdefaults.Setting[bool] { return g.PrivilegedContainers },
			`{"sandbox":{"dind":true}}`, ``, nil, `{"sandbox":{"dind":false}}`, "sandbox.dind"},
		{setupdefaults.GrantSharedCredentials, func(g setupdefaults.Grants) setupdefaults.Setting[bool] { return g.SharedCredentials },
			``, `{"sandboxEnv":{"forward":["AWS_PROFILE"]}}`, nil, `{"sandboxEnv":{"forward":[]}}`, "sandboxEnv.forward"},
		{setupdefaults.GrantExternalPlugins, func(g setupdefaults.Grants) setupdefaults.Setting[bool] { return g.ExternalPlugins },
			``, ``, func(o *setupdefaults.Overrides) { o.InheritHostPlugins = true }, ``, "inheritHostPlugins"},
		{setupdefaults.GrantUnattendedWrites, func(g setupdefaults.Grants) setupdefaults.Setting[bool] { return g.UnattendedWrites },
			``, `{"dispatch":{"planRefined":true}}`, nil, `{"dispatch":{"planRefined":false}}`, "dispatch.planRefined"},
		{setupdefaults.GrantBroaderTrust, func(g setupdefaults.Grants) setupdefaults.Setting[bool] { return g.BroaderTrust },
			`{"refinement":{"automerge":"eligible"}}`, ``, nil, `{"refinement":{"automerge":"off"}}`, "refinement.automerge"},
	}
	all := func(g setupdefaults.Grants) []setupdefaults.Setting[bool] {
		return []setupdefaults.Setting[bool]{g.CloudAccess, g.PrivilegedContainers, g.SharedCredentials, g.ExternalPlugins, g.UnattendedWrites, g.BroaderTrust}
	}

	for _, g := range grants {
		t.Run(string(g.category), func(t *testing.T) {
			// The category maps to a concrete key in the default table.
			row := tableRow(t, g.key)
			if row.Grant != g.category {
				t.Fatalf("%s carries category %q, want %q", g.key, row.Grant, g.category)
			}
			if row.Prompted() {
				t.Errorf("%s widens %s and must never be prompted", g.key, g.category)
			}

			// Nothing detected, however much, grants it; zero Overrides.
			in := fresh()
			in.Facts = allFacts()
			requireSetting(t, "ungranted", g.read(resolve(in).Grants), false, setupdefaults.SourceDefault)

			// An existing or explicit grant is carried through, and only it.
			in = fresh()
			in.Facts = allFacts()
			if g.repo != "" {
				in.Repo = b(g.repo)
			}
			if g.host != "" {
				in.Host = b(g.host)
			}
			want := setupdefaults.SourceExisting
			if g.explicit != nil {
				g.explicit(&in.Overrides)
				want = setupdefaults.SourceExplicit
			}
			r := resolve(in)
			requireSetting(t, "granted", g.read(r.Grants), true, want)
			on := 0
			for _, s := range all(r.Grants) {
				if s.Value {
					on++
				}
			}
			if on != 1 {
				t.Errorf("%d grants are on, want only %s: %+v", on, g.category, r.Grants)
			}

			// An existing denial is kept as a denial, not read as absent.
			if g.off != "" {
				in = fresh()
				in.Facts = allFacts()
				if strings.Contains(g.off, "sandboxEnv") || strings.Contains(g.off, "dispatch") {
					in.Host = b(g.off)
				} else {
					in.Repo = b(g.off)
				}
				requireSetting(t, "denied", g.read(resolve(in).Grants), false, setupdefaults.SourceExisting)
			}
		})
	}

	seen := map[setupdefaults.GrantCategory]bool{}
	for _, row := range setupdefaults.Table() {
		if row.Grant != "" {
			seen[row.Grant] = true
		}
	}
	for _, g := range grants {
		if !seen[g.category] {
			t.Errorf("no table row carries the %q category", g.category)
		}
	}
}

// -- AC 4: no excluded selectors ------------------------------------------------

func TestResolverExposesNoExcludedSelector(t *testing.T) {
	forbidden := []string{"database", "sqlite", "scheduler", "cache", "guard"}
	var names []string
	var walk func(reflect.Type, map[reflect.Type]bool)
	walk = func(typ reflect.Type, seen map[reflect.Type]bool) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || seen[typ] {
			return
		}
		seen[typ] = true
		for i := 0; i < typ.NumField(); i++ {
			names = append(names, typ.Field(i).Name)
			walk(typ.Field(i).Type, seen)
		}
	}
	seen := map[reflect.Type]bool{}
	for _, v := range []any{setupdefaults.Inputs{}, setupdefaults.Overrides{}, setupdefaults.Resolution{}, setupdefaults.Row{}} {
		walk(reflect.TypeOf(v), seen)
	}
	for _, row := range setupdefaults.Table() {
		names = append(names, row.Key)
	}
	if len(setupdefaults.Table()) == 0 {
		t.Fatal("the default table is empty")
	}
	if len(names) < 50 {
		t.Fatalf("only %d names inspected: the walk is not reaching the types", len(names))
	}
	for _, name := range names {
		for _, word := range forbidden {
			if strings.Contains(strings.ToLower(name), word) {
				t.Errorf("%q exposes a %s selector", name, word)
			}
		}
	}
}

func TestDefaultTableIsSortedAndCoversTheDocumentedRows(t *testing.T) {
	table := setupdefaults.Table()
	if !sort.SliceIsSorted(table, func(i, j int) bool { return table[i].Key < table[j].Key }) {
		t.Error("the default table must be sorted by key")
	}
	want := map[string]struct {
		scope setupdefaults.Scope
		def   string
		disp  setupdefaults.Disposition
	}{
		"dispatch.repos[].mode":           {setupdefaults.ScopeHost, "pr-only", setupdefaults.DispositionKeep},
		"dispatch.repos[].agent":          {setupdefaults.ScopeHost, "claude", setupdefaults.DispositionKeep},
		"dispatch.repos[].planAgent":      {setupdefaults.ScopeHost, "inherit", setupdefaults.DispositionAdvanced},
		"dispatch.repos[].implementAgent": {setupdefaults.ScopeHost, "inherit", setupdefaults.DispositionAdvanced},
		"dispatch.repos[].session":        {setupdefaults.ScopeHost, "cenci", setupdefaults.DispositionKeep},
		"dispatch.concurrencyCap":         {setupdefaults.ScopeHost, "3", setupdefaults.DispositionAdvanced},
		"dispatch.planRefined":            {setupdefaults.ScopeHost, "false", setupdefaults.DispositionAdvanced},
		"dispatch.loopEnabled":            {setupdefaults.ScopeHost, "false", setupdefaults.DispositionAdvanced},
		"automerge.enabled":               {setupdefaults.ScopeHost, "false", setupdefaults.DispositionAdvanced},
		"sandbox.dind":                    {setupdefaults.ScopeRepo, "false", setupdefaults.DispositionDerived},
		"sandbox.azure":                   {setupdefaults.ScopeRepo, "false", setupdefaults.DispositionAdvanced},
		"sandbox.plugins":                 {setupdefaults.ScopeRepo, "cenci,cenci-watch", setupdefaults.DispositionAdvanced},
		"refinement.confirmBeforeApply":   {setupdefaults.ScopeRepo, "false", setupdefaults.DispositionAdvanced},
		"refinement.automerge":            {setupdefaults.ScopeRepo, "off", setupdefaults.DispositionAdvanced},
		"runtime":                         {setupdefaults.ScopeExplicit, "herdr", setupdefaults.DispositionAdvanced},
		"inheritHostPlugins":              {setupdefaults.ScopeExplicit, "false", setupdefaults.DispositionAdvanced},
	}
	for key, w := range want {
		row := tableRow(t, key)
		if row.Scope != w.scope || row.Default != w.def || row.Disposition != w.disp {
			t.Errorf("%s = {%s, %q, %s}, want {%s, %q, %s}", key, row.Scope, row.Default, row.Disposition, w.scope, w.def, w.disp)
		}
	}
}

// -- Refinement rows (assigned to this ticket by docs/configuration-defaults.md) --

func TestRefinementDefaults(t *testing.T) {
	r := resolve(fresh())
	requireSetting(t, "confirmBeforeApply", r.Refinement.ConfirmBeforeApply, false, setupdefaults.SourceDefault)
	requireSetting(t, "refinement automerge", r.Refinement.Automerge, setupdefaults.RefinementAutomergeOff, setupdefaults.SourceDefault)
}

func TestRefinementExistingValuesArePreserved(t *testing.T) {
	in := fresh()
	in.Repo = b(`{"refinement":{"autonomy":"lean","confirmBeforeApply":true,"automerge":"eligible"}}`)
	r := resolve(in)
	requireSetting(t, "confirmBeforeApply", r.Refinement.ConfirmBeforeApply, true, setupdefaults.SourceExisting)
	requireSetting(t, "refinement automerge", r.Refinement.Automerge, setupdefaults.RefinementAutomergeEligible, setupdefaults.SourceExisting)
	requireNotBlocked(t, r)

	in.Repo = b(`{"refinement":{"confirmBeforeApply":false,"automerge":"off"}}`)
	r = resolve(in)
	requireSetting(t, "confirmBeforeApply", r.Refinement.ConfirmBeforeApply, false, setupdefaults.SourceExisting)
	requireSetting(t, "refinement automerge", r.Refinement.Automerge, setupdefaults.RefinementAutomergeOff, setupdefaults.SourceExisting)
}

func TestRefinementMalformedValuesFailClosedLikeTheRefineSkill(t *testing.T) {
	// flow/skills/refine/SKILL.md: a malformed confirmBeforeApply means true and
	// a malformed automerge means off.
	for name, repo := range map[string]string{
		"string confirm": `{"refinement":{"confirmBeforeApply":"yes"}}`,
		"null confirm":   `{"refinement":{"confirmBeforeApply":null}}`,
	} {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			in.Repo = b(repo)
			r := resolve(in)
			requireBlocking(t, r, setupdefaults.DiagMalformed, "refinement.confirmBeforeApply")
			if !r.Refinement.ConfirmBeforeApply.Value {
				t.Error("a malformed confirmBeforeApply must resolve to true")
			}
		})
	}
	for name, repo := range map[string]string{
		"unknown value": `{"refinement":{"automerge":"on"}}`,
		"null":          `{"refinement":{"automerge":null}}`,
		"boolean":       `{"refinement":{"automerge":true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			in.Repo = b(repo)
			r := resolve(in)
			requireBlocking(t, r, setupdefaults.DiagMalformed, "refinement.automerge")
			if r.Refinement.Automerge.Value != setupdefaults.RefinementAutomergeOff || r.Grants.BroaderTrust.Value {
				t.Errorf("a malformed automerge must resolve to off, got %q trust=%v", r.Refinement.Automerge.Value, r.Grants.BroaderTrust.Value)
			}
		})
	}
}

// -- AC 5: omitted values, explicit denials, customized setups, malformed input --

func TestOmittedValuesAreToldApartFromExplicitDenials(t *testing.T) {
	omitted := resolve(fresh())
	in := fresh()
	in.Repo = b(`{"sandbox":{"azure":false}}`)
	in.Host = b(`{"automerge":{"enabled":false},"dispatch":{"repos":[{"repo":"Owner/Repo","mode":"off"}]}}`)
	denied := resolve(in)

	requireSetting(t, "omitted azure", omitted.Sandbox.Azure, false, setupdefaults.SourceDefault)
	requireSetting(t, "denied azure", denied.Sandbox.Azure, false, setupdefaults.SourceExisting)
	requireSetting(t, "omitted automerge", omitted.Automerge, false, setupdefaults.SourceDefault)
	requireSetting(t, "denied automerge", denied.Automerge, false, setupdefaults.SourceExisting)
	requireSetting(t, "omitted mode", omitted.Mode, setupdefaults.ModePROnly, setupdefaults.SourceDefault)
	// An explicit off is never overwritten by the PR-only recommendation.
	requireSetting(t, "denied mode", denied.Mode, setupdefaults.ModeOff, setupdefaults.SourceExisting)
	requireNotBlocked(t, denied)
}

func TestEnrollmentWithoutAModeKeepsLegacy(t *testing.T) {
	in := fresh()
	in.Host = entry(``)
	r := resolve(in)
	requireSetting(t, "mode", r.Mode, setupdefaults.ModeLegacy, setupdefaults.SourceExisting)
	if !r.Enrolled || r.ProposeEnroll {
		t.Errorf("an existing enrollment is kept as it is, got enrolled=%v propose=%v", r.Enrolled, r.ProposeEnroll)
	}
}

func TestCustomizedSetupIsPreserved(t *testing.T) {
	host := b(`{
		"future": {"kept": true},
		"automerge": {"enabled": true},
		"dispatch": {
			"model": "opus",
			"concurrencyCap": 2,
			"agentLimits": {"codex": {"fiveHourTokens": 5, "weeklyTokens": 50}},
			"agentBudgetFloors": {"codex": 10},
			"repos": [{
				"repo": "owner/repo", "mode": "eligible-automerge", "agent": "codex",
				"planAgent": "claude", "implementAgent": "codex",
				"session": "work", "concurrencyCap": 1, "unknownEntryKey": 7
			}]
		}
	}`)
	in := fresh()
	in.Host = host
	in.Repo = b(`{"unknownRepoKey":[1,2],"sandbox":{"plugins":["cenci"],"memoryLimit":"4g"}}`)
	in.Facts = allFacts()
	r := resolve(in)

	requireSetting(t, "mode", r.Mode, setupdefaults.ModeEligibleAutomerge, setupdefaults.SourceExisting)
	requireSetting(t, "agent", r.Agent, setupdefaults.AgentCodex, setupdefaults.SourceExisting)
	requireSetting(t, "plan agent", r.PlanAgent, setupdefaults.AgentClaude, setupdefaults.SourceExisting)
	requireSetting(t, "implement agent", r.ImplementAgent, setupdefaults.AgentCodex, setupdefaults.SourceExisting)
	requireSetting(t, "session", r.Session, "work", setupdefaults.SourceExisting)
	requireSetting(t, "model", r.Model, "opus", setupdefaults.SourceExisting)
	requireSetting(t, "host capacity", r.HostCapacity, 2, setupdefaults.SourceExisting)
	requireSetting(t, "automerge", r.Automerge, true, setupdefaults.SourceExisting)
	if r.RepoCapacity.Value == nil || *r.RepoCapacity.Value != 1 {
		t.Errorf("repo capacity = %+v, want 1", r.RepoCapacity)
	}
	if r.AgentLimits.Value != `{"codex":{"fiveHourTokens":5,"weeklyTokens":50}}` || r.AgentLimits.Source != setupdefaults.SourceExisting {
		t.Errorf("agent limits = %+v", r.AgentLimits)
	}
	if r.BudgetFloors.Value != `{"codex":10}` || r.BudgetFloors.Source != setupdefaults.SourceExisting {
		t.Errorf("budget floors = %+v", r.BudgetFloors)
	}
	if !r.Enrolled || r.ProposeEnroll {
		t.Errorf("an enrolled repository proposes no new enrollment, got enrolled=%v propose=%v", r.Enrolled, r.ProposeEnroll)
	}
	if len(r.Diagnostics) != 0 {
		t.Errorf("unknown keys are preserved silently, got %+v", r.Diagnostics)
	}
}

func TestEnrollmentFailsClosedWhenItCannotBeTrusted(t *testing.T) {
	cases := map[string]func(*setupdefaults.Inputs){
		"duplicate entry": func(in *setupdefaults.Inputs) {
			in.Host = b(`{"dispatch":{"repos":[{"repo":"Owner/Repo","mode":"pr-only"},{"repo":"Owner/Repo","mode":"pr-only"}]}}`)
		},
		"case-variant duplicate": func(in *setupdefaults.Inputs) {
			in.Host = b(`{"dispatch":{"repos":[{"repo":"Owner/Repo","mode":"pr-only"},{"repo":"owner/REPO","mode":"pr-only"}]}}`)
		},
		"null mode":                 func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":null`) },
		"empty mode":                func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":""`) },
		"unknown mode":              func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"yolo"`) },
		"non-string mode":           func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":3`) },
		"invalid agent":             func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","agent":"gemini"`) },
		"null agent":                func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","agent":null`) },
		"invalid plan agent":        func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","planAgent":"gemini"`) },
		"invalid implement agent":   func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","implementAgent":3`) },
		"case-variant mode key":     func(in *setupdefaults.Inputs) { in.Host = entry(`"Mode":"eligible-automerge"`) },
		"case-variant agent key":    func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","Agent":"codex"`) },
		"invalid host json":         func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":`) },
		"host is not an object":     func(in *setupdefaults.Inputs) { in.Host = b(`[]`) },
		"dispatch is not an object": func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":[]}`) },
		"repos is not an array":     func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":{}}}`) },
		"unreadable host config":    func(in *setupdefaults.Inputs) { in.Host, in.HostUnreadable = nil, true },
		// localmode.Load refuses the whole file for these entries.
		"number entry":            func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":[3]}}`) },
		"string entry":            func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":["Owner/Repo"]}}`) },
		"array entry":             func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":[[]]}}`) },
		"non-string repo":         func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":[{"repo":5,"mode":"off"}]}}`) },
		"non-string variant repo": func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":[{"Repo":5,"mode":"off"}]}}`) },
		"exact and variant repo":  func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":[{"repo":"me/r","Repo":"x/y"}]}}`) },
		"blank repo name input":   func(in *setupdefaults.Inputs) { in.RepoName = "  " },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			setup(&in)
			in.Facts = allFacts()
			r := resolve(in)
			if r.Mode.Value != setupdefaults.ModeOff {
				t.Fatalf("mode = %q, want off: an enrollment that cannot be trusted must never read as the no-enrollment pr-only default", r.Mode.Value)
			}
			if !r.Blocked() {
				t.Fatalf("no blocking diagnostic: %+v", r.Diagnostics)
			}
			if r.Activation.Loop.Value || r.Automerge.Value || r.Grants.UnattendedWrites.Value {
				t.Error("an untrusted enrollment must leave activation and grants off")
			}
		})
	}
}

func TestMalformedEnrollmentEntriesAreNamedAndNullEntriesAreSkipped(t *testing.T) {
	blocking := map[string]struct{ host, key string }{
		"number entry":      {`{"dispatch":{"repos":[3]}}`, "dispatch.repos[]"},
		"string entry":      {`{"dispatch":{"repos":["Owner/Repo"]}}`, "dispatch.repos[]"},
		"non-string repo":   {`{"dispatch":{"repos":[{"repo":5,"mode":"off"}]}}`, "dispatch.repos[].repo"},
		"exact and variant": {`{"dispatch":{"repos":[{"repo":"me/r","Repo":"x/y"}]}}`, "dispatch.repos[].repo"},
	}
	for name, tc := range blocking {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			in.Host = b(tc.host)
			r := resolve(in)
			requireBlocking(t, r, setupdefaults.DiagMalformed, tc.key)
			if d, _ := find(r, setupdefaults.DiagMalformed, tc.key); d.Scope != setupdefaults.ScopeHost {
				t.Errorf("scope = %s, want host", d.Scope)
			}
			requireSetting(t, "mode", r.Mode, setupdefaults.ModeOff, setupdefaults.SourceDefault)
			if r.ProposeEnroll {
				t.Error("an untrusted enrollment must not propose enrolling")
			}
		})
	}

	// localmode.Load accepts and skips a null entry and an entry with a null or
	// blank repo name, so none of them blocks.
	skipped := map[string]string{
		"null entry":      `{"dispatch":{"repos":[null]}}`,
		"null repo":       `{"dispatch":{"repos":[{"repo":null,"mode":"off"}]}}`,
		"blank repo name": `{"dispatch":{"repos":[{"repo":"  ","mode":"off"}]}}`,
	}
	for name, host := range skipped {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			in.Host = b(host)
			r := resolve(in)
			requireNotBlocked(t, r)
			requireSetting(t, "mode", r.Mode, setupdefaults.ModePROnly, setupdefaults.SourceDefault)
			if r.Enrolled || !r.ProposeEnroll {
				t.Errorf("a skipped entry is no enrollment, got enrolled=%v propose=%v", r.Enrolled, r.ProposeEnroll)
			}
		})
	}

	t.Run("a null entry beside a real enrollment", func(t *testing.T) {
		in := fresh()
		in.Host = b(`{"dispatch":{"repos":[null,{"repo":"Owner/Repo","mode":"pr-only"}]}}`)
		r := resolve(in)
		requireNotBlocked(t, r)
		requireSetting(t, "mode", r.Mode, setupdefaults.ModePROnly, setupdefaults.SourceExisting)
		if !r.Enrolled {
			t.Error("the real entry must still enroll")
		}
	})
}

func TestBlankRepoNameIsInvalidInputAndNeverProposesEnrollment(t *testing.T) {
	hosts := map[string][]byte{
		"fresh host":        b(`{}`),
		"existing mode off": entry(`"mode":"off"`),
		"existing pr-only":  entry(`"mode":"pr-only"`),
		"swiftbar observer": b(`{}`),
	}
	for name, host := range hosts {
		for _, blank := range []string{"", "   ", "\t\n"} {
			t.Run(fmt.Sprintf("%s %q", name, blank), func(t *testing.T) {
				in := fresh()
				in.Host = host
				in.RepoName = blank
				in.Facts.SwiftBarPlugin = name == "swiftbar observer"
				r := resolve(in)
				requireBlocking(t, r, setupdefaults.DiagInvalidInput, "repoName")
				if d, _ := find(r, setupdefaults.DiagInvalidInput, "repoName"); d.Scope != setupdefaults.ScopeExplicit {
					t.Errorf("scope = %s, want explicit", d.Scope)
				}
				if r.Mode.Value != setupdefaults.ModeOff {
					t.Errorf("mode = %q, want off", r.Mode.Value)
				}
				if r.ProposeEnroll {
					t.Error("a caller that cannot name the repository must not get an enroll proposal")
				}
				if r.Role.Value == setupdefaults.RoleObserver {
					t.Error("an untrusted resolution must not claim the observer role")
				}
			})
		}
	}
}

func TestNestedCaseVariantHostKeysAreMalformedNotAbsent(t *testing.T) {
	cases := map[string]struct{ host, key string }{
		"automerge.Enabled":   {`{"automerge":{"Enabled":true}}`, "automerge.enabled"},
		"sandboxEnv.Forward":  {`{"sandboxEnv":{"Forward":["AWS_PROFILE"]}}`, "sandboxEnv.forward"},
		"agents.Claude":       {`{"agents":{"Claude":{"model":"opus"}}}`, "agents.claude"},
		"agents.claude.Model": {`{"agents":{"claude":{"Model":"opus"}}}`, "agents.model"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			in.Host = b(tc.host)
			r := resolve(in)
			requireBlocking(t, r, setupdefaults.DiagMalformed, tc.key)
			if d, _ := find(r, setupdefaults.DiagMalformed, tc.key); d.Scope != setupdefaults.ScopeHost {
				t.Errorf("scope = %s, want host", d.Scope)
			}
			if r.Automerge.Value || r.Grants.SharedCredentials.Value || r.Model.Value != "" {
				t.Errorf("a case-variant key must never take effect: automerge=%v credentials=%v model=%q",
					r.Automerge.Value, r.Grants.SharedCredentials.Value, r.Model.Value)
			}
		})
	}
}

// -- Narrowing: each branch has a fixture that is red without it --------------------

func TestUntrustedEnrollmentNarrowsLoopWritesAndAutomerge(t *testing.T) {
	const host = `{"automerge":{"enabled":true},"dispatch":{"loopEnabled":true,"planRefined":true,"repos":[{"repo":"Owner/Repo","mode":"%s"}]}}`

	// Control: with a trusted enrollment the same host config keeps all three on,
	// so the narrowed case below cannot pass by the values never being on.
	in := fresh()
	in.Host = b(fmt.Sprintf(host, "pr-only"))
	r := resolve(in)
	requireSetting(t, "control loop", r.Activation.Loop, true, setupdefaults.SourceExisting)
	requireSetting(t, "control writes", r.Grants.UnattendedWrites, true, setupdefaults.SourceExisting)
	requireSetting(t, "control automerge", r.Automerge, true, setupdefaults.SourceExisting)

	in.Host = b(fmt.Sprintf(host, "yolo"))
	r = resolve(in)
	requireBlocking(t, r, setupdefaults.DiagMalformed, "dispatch.repos[].mode")
	for name, s := range map[string]setupdefaults.Setting[bool]{
		"loop": r.Activation.Loop, "unattended writes": r.Grants.UnattendedWrites, "automerge": r.Automerge,
	} {
		if s.Value || s.Source != setupdefaults.SourceDetected || s.Note != "enrollment cannot be trusted" {
			t.Errorf("%s = %+v, want off from detection with the untrusted note", name, s)
		}
	}
}

func TestObserverHostNarrowsLoopAndNestedDocker(t *testing.T) {
	in := fresh()
	in.Host = b(`{"dispatch":{"loopEnabled":true}}`)
	in.Repo = b(`{"sandbox":{"dind":true}}`)
	in.Facts.Sysbox, in.Facts.Docker = true, true

	// Control: without the SwiftBar plugin both stay on.
	r := resolve(in)
	requireSetting(t, "control loop", r.Activation.Loop, true, setupdefaults.SourceExisting)
	if !r.Sandbox.DindEffective.Value {
		t.Fatal("control: a verified sysbox host with an existing dind true must have it effective")
	}

	in.Facts.SwiftBarPlugin = true
	r = resolve(in)
	requireSetting(t, "role", r.Role, setupdefaults.RoleObserver, setupdefaults.SourceDetected)
	if r.Activation.Loop.Value || r.Activation.Loop.Source != setupdefaults.SourceDetected || r.Activation.Loop.Note != "observer host" {
		t.Errorf("loop = %+v, want off from detection with the observer note", r.Activation.Loop)
	}
	requireSetting(t, "dind requested", r.Sandbox.DindRequested, true, setupdefaults.SourceExisting)
	if r.Sandbox.DindEffective.Value || r.Sandbox.DindEffective.Note == "" {
		t.Errorf("dind effective = %+v, want off with a note", r.Sandbox.DindEffective)
	}
}

func TestDindIsOffWhenTheHostOSIsUnverifiable(t *testing.T) {
	in := fresh()
	in.Repo = b(`{"sandbox":{"dind":true}}`)
	in.Facts.Sysbox, in.Facts.Docker = true, true
	if !resolve(in).Sandbox.DindEffective.Value {
		t.Fatal("control: linux with a verified sysbox and Docker must have dind effective")
	}

	for _, goos := range []string{"", "freebsd"} {
		in.Facts.OS = goos
		r := resolve(in)
		requireSetting(t, "dind requested", r.Sandbox.DindRequested, true, setupdefaults.SourceExisting)
		if r.Sandbox.DindEffective.Value || r.Sandbox.DindEffective.Verified || r.Sandbox.DindEffective.Note == "" {
			t.Errorf("OS %q: dind effective = %+v, want off with a note", goos, r.Sandbox.DindEffective)
		}
	}
}

func TestUntrustedHostNeverLeavesNestedDockerEffective(t *testing.T) {
	hosts := map[string]func(*setupdefaults.Inputs){
		"malformed host config":  func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":`) },
		"unreadable host config": func(in *setupdefaults.Inputs) { in.Host, in.HostUnreadable = nil, true },
		"unknown enrollment mode": func(in *setupdefaults.Inputs) {
			in.Host = entry(`"mode":"yolo"`)
		},
		"non-object entry": func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"repos":[3]}}`) },
	}
	for name, setup := range hosts {
		t.Run(name, func(t *testing.T) {
			in := fresh()
			in.Repo = b(`{"sandbox":{"dind":true}}`)
			// Sysbox and Docker are both verified, so only the held-host check
			// (not the Docker or sysbox gate) can keep nested Docker off here.
			in.Facts.Sysbox, in.Facts.Docker = true, true
			setup(&in)
			r := resolve(in)
			requireSetting(t, "dind requested", r.Sandbox.DindRequested, true, setupdefaults.SourceExisting)
			if r.Sandbox.DindEffective.Value || r.Sandbox.DindEffective.Verified {
				t.Errorf("dind effective = %+v, want off", r.Sandbox.DindEffective)
			}
			const heldNote = "host configuration cannot be trusted: nested Docker stays off"
			if r.Sandbox.DindEffective.Note != heldNote {
				t.Errorf("dind effective note = %q, want the held-host note %q", r.Sandbox.DindEffective.Note, heldNote)
			}
		})
	}
}

func TestCaseVariantKnownKeysAreMalformedNotAbsent(t *testing.T) {
	t.Run("Mode in an enrollment", func(t *testing.T) {
		in := fresh()
		in.Host = entry(`"Mode":"pr-only"`)
		r := resolve(in)
		requireBlocking(t, r, setupdefaults.DiagMalformed, "dispatch.repos[].mode")
		if r.Mode.Value != setupdefaults.ModeOff {
			t.Errorf("mode = %q, want off", r.Mode.Value)
		}
	})
	t.Run("SandboxEnabled in the legacy file", func(t *testing.T) {
		in := fresh()
		in.Repo, in.RepoLegacy = nil, b(`{"SandboxEnabled":true}`)
		r := resolve(in)
		requireBlocking(t, r, setupdefaults.DiagMalformed, "sandboxEnabled")
		if r.Sandbox.Enabled.Value != setupdefaults.TriAbsent {
			t.Errorf("sandbox.enabled = %q, want absent", r.Sandbox.Enabled.Value)
		}
	})
	t.Run("a case-variant sandbox key", func(t *testing.T) {
		in := fresh()
		in.Repo = b(`{"Sandbox":{"dind":true}}`)
		r := resolve(in)
		requireBlocking(t, r, setupdefaults.DiagMalformed, "sandbox")
		if r.Sandbox.DindEffective.Value {
			t.Error("a case-variant sandbox block must not turn dind on")
		}
	})
	t.Run("JSON null", func(t *testing.T) {
		for name, repo := range map[string]string{
			"sandbox.dind":    `{"sandbox":{"dind":null}}`,
			"sandbox.azure":   `{"sandbox":{"azure":null}}`,
			"sandbox.enabled": `{"sandbox":{"enabled":null}}`,
		} {
			in := fresh()
			in.Repo = b(repo)
			r := resolve(in)
			requireBlocking(t, r, setupdefaults.DiagMalformed, name)
			if r.Sandbox.DindEffective.Value || r.Sandbox.Azure.Value || r.Grants.CloudAccess.Value {
				t.Errorf("%s: a null must never grant", name)
			}
		}
	})
}

func TestMalformedInputBlocksAndFailsClosed(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*setupdefaults.Inputs)
		key   string
		check func(*testing.T, setupdefaults.Resolution)
	}{
		{"repo is invalid JSON", func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":`) }, "repo", nil},
		{"repo is not an object", func(in *setupdefaults.Inputs) { in.Repo = b(`[1]`) }, "repo", nil},
		{"repo is null", func(in *setupdefaults.Inputs) { in.Repo = b(`null`) }, "repo", nil},
		{"dind is a string", func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":{"dind":"yes"}}`) }, "sandbox.dind", func(t *testing.T, r setupdefaults.Resolution) {
			if r.Sandbox.DindEffective.Value || r.Grants.PrivilegedContainers.Value {
				t.Error("a malformed dind must not grant")
			}
		}},
		{"azure is a number", func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":{"azure":1}}`) }, "sandbox.azure", func(t *testing.T, r setupdefaults.Resolution) {
			if r.Grants.CloudAccess.Value {
				t.Error("a malformed azure must not grant")
			}
			// The request itself reads as off, not as the malformed value.
			requireSetting(t, "azure request", r.Sandbox.Azure, false, setupdefaults.SourceDefault)
			if r.Sandbox.AzureConsent.Value || r.Sandbox.AzureEffective.Value {
				t.Error("a malformed azure must leave host consent and access off")
			}
		}},
		{"plugins is a string", func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":{"plugins":"cenci"}}`) }, "sandbox.plugins", nil},
		{"sandbox is not an object", func(in *setupdefaults.Inputs) { in.Repo = b(`{"sandbox":3}`) }, "sandbox", nil},
		{"loopEnabled is a string", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"loopEnabled":"true"}}`) }, "dispatch.loopEnabled", func(t *testing.T, r setupdefaults.Resolution) {
			if r.Activation.Loop.Value {
				t.Error("a malformed loopEnabled must leave activation off")
			}
		}},
		{"planRefined is null", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"planRefined":null}}`) }, "dispatch.planRefined", func(t *testing.T, r setupdefaults.Resolution) {
			if r.Grants.UnattendedWrites.Value {
				t.Error("a malformed planRefined must not grant")
			}
		}},
		{"automerge.enabled is a string", func(in *setupdefaults.Inputs) { in.Host = b(`{"automerge":{"enabled":"on"}}`) }, "automerge.enabled", func(t *testing.T, r setupdefaults.Resolution) {
			if r.Automerge.Value {
				t.Error("a malformed automerge.enabled must resolve to off")
			}
		}},
		{"host concurrency cap is a string", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"concurrencyCap":"3"}}`) }, "dispatch.concurrencyCap", nil},
		{"host concurrency cap is negative", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"concurrencyCap":-1}}`) }, "dispatch.concurrencyCap", nil},
		{"repo concurrency cap is fractional", func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","concurrencyCap":1.5`) }, "dispatch.repos[].concurrencyCap", nil},
		{"session is a number", func(in *setupdefaults.Inputs) { in.Host = entry(`"mode":"pr-only","session":4`) }, "dispatch.repos[].session", nil},
		{"model is a number", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"model":4}}`) }, "dispatch.model", nil},
		{"default agent is unknown", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"defaultAgent":"gemini"}}`) }, "dispatch.defaultAgent", nil},
		{"host default agent is unknown", func(in *setupdefaults.Inputs) { in.Host = b(`{"defaultAgent":3}`) }, "defaultAgent", nil},
		{"agent limits is a string", func(in *setupdefaults.Inputs) { in.Host = b(`{"dispatch":{"agentLimits":"lots"}}`) }, "dispatch.agentLimits", nil},
		{"sandbox env forward is a string", func(in *setupdefaults.Inputs) { in.Host = b(`{"sandboxEnv":{"forward":"AWS"}}`) }, "sandboxEnv.forward", func(t *testing.T, r setupdefaults.Resolution) {
			if r.Grants.SharedCredentials.Value {
				t.Error("a malformed forward list must not grant")
			}
		}},
		{"gate is a list", func(in *setupdefaults.Inputs) { in.Repo = b(`{"gateCommand":["make"]}`) }, "gateCommand", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := fresh()
			tc.setup(&in)
			r := resolve(in)
			requireBlocking(t, r, setupdefaults.DiagMalformed, tc.key)
			if tc.check != nil {
				tc.check(t, r)
			}
		})
	}
}

func TestDefaultAgentSourcesThatDisagreeAreDiagnosedWithoutBlocking(t *testing.T) {
	in := fresh()
	in.Host = b(`{"defaultAgent":"codex","dispatch":{"defaultAgent":"claude"}}`)
	r := resolve(in)
	d, ok := find(r, setupdefaults.DiagDefaultAgentConflict, "defaultAgent")
	if !ok || d.Blocking || d.Scope != setupdefaults.ScopeHost {
		t.Fatalf("want a non-blocking host default-agent-conflict, got %+v", r.Diagnostics)
	}
	// The dispatch key wins: it is the one the dispatch loop reads.
	requireSetting(t, "agent", r.Agent, setupdefaults.AgentClaude, setupdefaults.SourceExisting)
	requireNotBlocked(t, r)

	in.Host = b(`{"defaultAgent":"codex","dispatch":{"defaultAgent":"codex"}}`)
	if _, ok := find(resolve(in), setupdefaults.DiagDefaultAgentConflict, "defaultAgent"); ok {
		t.Error("two sources that agree are not a conflict")
	}
}

func TestEnrollmentMatchingIsCaseInsensitiveAndIgnoresOtherRepositories(t *testing.T) {
	in := fresh()
	in.Host = b(`{"dispatch":{"repos":[
		{"repo":"owner/repo","mode":"pr-only","agent":"codex"},
		{"repo":"someone/else","mode":"yolo"},
		{"repo":"   ","mode":"yolo"},
		{"repo":"third/one"}
	]}}`)
	r := resolve(in)
	requireSetting(t, "mode", r.Mode, setupdefaults.ModePROnly, setupdefaults.SourceExisting)
	requireSetting(t, "agent", r.Agent, setupdefaults.AgentCodex, setupdefaults.SourceExisting)
	if !r.Enrolled {
		t.Error("a case-variant repository name is the same enrollment")
	}
	requireNotBlocked(t, r)

	in = fresh()
	in.Host = b(`{"dispatch":{"repos":[{"repo":"someone/else","mode":"off"}]}}`)
	requireSetting(t, "unenrolled mode", resolve(in).Mode, setupdefaults.ModePROnly, setupdefaults.SourceDefault)
}

// -- Determinism -------------------------------------------------------------------

func TestRepeatResolutionIsIdentical(t *testing.T) {
	in := fresh()
	in.Facts = allFacts()
	in.Repo = b(`{"sandbox":{"plugins":["cenci-watch","cenci"],"azure":false},"automerge":{"enabled":true},"gateCommand":"make gate"}`)
	in.Host = b(`{"gateCommand":"x","dispatch":{"repos":[{"repo":"Owner/Repo","mode":"pr-only","Agent":"codex"}]},"defaultAgent":"codex","dispatch2":1}`)

	first, second := resolve(in), resolve(in)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("two resolutions differ:\n%+v\n%+v", first, second)
	}
	j1, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	j2, _ := json.Marshal(second)
	if string(j1) != string(j2) {
		t.Fatalf("two resolutions marshal differently:\n%s\n%s", j1, j2)
	}
	if len(first.Diagnostics) < 2 {
		t.Fatalf("the fixture must produce several diagnostics to exercise ordering, got %+v", first.Diagnostics)
	}
}

func TestKeyOrderInTheInputDoesNotChangeTheResolution(t *testing.T) {
	a, c := fresh(), fresh()
	a.Host = b(`{"dispatch":{"model":"opus","concurrencyCap":2},"defaultAgent":"codex"}`)
	c.Host = b(`{"defaultAgent":"codex","dispatch":{"concurrencyCap":2,"model":"opus"}}`)
	requirePopulated(t, resolve(a))
	if !reflect.DeepEqual(resolve(a), resolve(c)) {
		t.Fatal("member order changed the resolution")
	}
	requireSetting(t, "model", resolve(c).Model, "opus", setupdefaults.SourceExisting)
}

func TestDiagnosticsAreSortedAndSlicesMarshalAsArrays(t *testing.T) {
	in := fresh()
	in.Repo = b(`{"dispatch":{"loopEnabled":true},"automerge":{"enabled":true},"sandbox":{"dind":"x","azure":"y"},"planning":{"attended":true}}`)
	r := resolve(in)
	less := func(i, j int) bool {
		a, c := r.Diagnostics[i], r.Diagnostics[j]
		if a.Key != c.Key {
			return a.Key < c.Key
		}
		if a.Scope != c.Scope {
			return a.Scope < c.Scope
		}
		return a.Code < c.Code
	}
	if len(r.Diagnostics) < 4 || !sort.SliceIsSorted(r.Diagnostics, less) {
		t.Fatalf("diagnostics must be sorted by key, scope, code: %+v", r.Diagnostics)
	}

	clean, err := json.Marshal(resolve(fresh()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(clean), `"diagnostics":[]`) {
		t.Errorf("empty diagnostics must marshal as [], got %s", clean)
	}

	in = fresh()
	in.Detection = setupdefaults.Detection{}
	empty, _ := json.Marshal(resolve(in))
	if !strings.Contains(string(empty), `"gates":{"value":[]`) {
		t.Errorf("empty gates must marshal as [], got %s", empty)
	}
}

func TestDiagnosticsNeverEchoConfigValues(t *testing.T) {
	const secret = "s3cr3t-value-xyz"
	in := fresh()
	in.Repo = b(`{"sandbox":{"dind":"` + secret + `"},"` + secret + `":1}`)
	in.Host = b(`{"dispatch":{"repos":[{"repo":"Owner/Repo","mode":"` + secret + `"}]}}`)
	in.Overrides.Mode = secret
	r := resolve(in)
	// The three bad inputs must each be diagnosed, so the leak check is not
	// passing on an empty resolution.
	requireBlocking(t, r, setupdefaults.DiagInvalidInput, "mode")
	requireBlocking(t, r, setupdefaults.DiagMalformed, "sandbox.dind")
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), secret) {
		t.Fatalf("a config value leaked into the resolution: %s", out)
	}
}

// -- AC 6: a stdlib-only, pure leaf package -------------------------------------------

func TestPackageImportsOnlyThePureStandardLibrary(t *testing.T) {
	// A standard-library path has no dot in its first element. The OS-facing
	// packages are refused too: the resolver only recommends over decoded input.
	osFacing := map[string]bool{
		"os": true, "os/exec": true, "os/user": true, "syscall": true, "io/fs": true,
		"path/filepath": true, "net": true, "net/http": true,
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
				t.Errorf("%s imports %q: setupdefaults must import only the standard library", name, path)
			}
			if osFacing[path] {
				t.Errorf("%s imports %q: the resolver must not reach the OS", name, path)
			}
		}
	}
	if checked < 3 {
		t.Fatalf("checked %d source files, want defaults.go, resolve.go and legacy.go", checked)
	}
}
