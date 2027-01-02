package dispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// Simulates the client turns while exercising normal dispatch, persisted
// authorization, board transitions, and execution's approval gate.
func TestRunOnce_SplitClientsFreshPlanWithoutHumanAnswer(t *testing.T) {
	for _, planner := range []string{"claude", "codex"} {
		for _, worker := range []string{"claude", "codex"} {
			t.Run(planner+" to "+worker, func(t *testing.T) { splitClientHandoff(t, planner, worker, "") })
		}
	}
	t.Run("policy change", func(t *testing.T) { splitClientHandoff(t, "codex", "codex", "policy") })
	t.Run("plan change", func(t *testing.T) { splitClientHandoff(t, "codex", "codex", "plan") })
}

func splitClientHandoff(t *testing.T, planner, worker, change string) {
	t.Helper()
	h := newChainHarness(t)
	h.commitAndPushConfig(chainRepoConfigLean)
	h.seedPermission("octocat", "admin")
	h.seedIssue(101, "Small trusted ticket", "body", []string{"Refined", "agent:claude"}, []string{"octocat"})
	cfg := chainSplitClients(chainConfig(h))
	cfg.Repos[0].PlanAgent = []byte(fmt.Sprintf("%q", planner))
	cfg.Repos[0].ImplementAgent = []byte(fmt.Sprintf("%q", worker))
	path := filepath.Join(t.TempDir(), "fleet.json")
	writeChainDispatchConfigFile(t, path, cfg)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	launches, decisions, _ := chainCapturePass(t, h, cfg, false)
	if len(launches) != 1 || launches[0].Agent != planner || launches[0].Ticket != "101 --plan-only" || !launches[0].Unattended {
		t.Fatalf("planning launches = %+v, decisions = %+v, want unattended %s plan-only", launches, decisions, planner)
	}
	opts := pipeline.Opts{Stage: "prepare", ID: "101", RepoRoot: h.local}
	if _, err := pipeline.Run(opts); err != nil {
		t.Fatal(err)
	}
	planPath := writeChainPlan(t, h.local, 101, [][2]string{
		{"createdAt", h.world().Issues[101].UpdatedAt},
		{"status", "planned"}, {"approval", "lean"}, {"planCommitSha", gitTest(t, h.local, "rev-parse", "HEAD")},
	})
	if _, err := pipeline.Run(h.authorizeOpts("101", pipeline.AuthorizationLean)); err != nil {
		t.Fatal(err)
	}
	state, err := pipeline.GetArtifacts(pipeline.ArtifactOpts{ID: "101", RepoRoot: h.local})
	if err != nil {
		t.Fatal(err)
	}
	auth, class := pipeline.ParseAuthorization(state.Authorization)
	if state.Stage != pipeline.StageWaitingForPlanApproval || auth.Kind != pipeline.AuthorizationLean ||
		class != pipeline.AuthorizationRecorded || auth.PlanSHA256 != pipeline.PlanFingerprint(string(chainReadFile(t, planPath))) {
		t.Fatalf("handoff artifacts = %+v, want a ready plan bound to the exact file before execution", state)
	}
	if _, err := pipeline.ApplyLabelTransition(pipeline.LabelOpts{ID: "101", RepoRoot: h.local, RepoSlug: h.repo, Transition: "planned"}); err != nil {
		t.Fatal(err)
	}
	if got := gitTest(t, h.local, "worktree", "list", "--porcelain"); !strings.HasPrefix(got, "worktree ") || strings.Contains(got, "\nworktree ") {
		t.Fatalf("planning created a worktree: %s", got)
	}

	launches, decisions, _ = chainCapturePass(t, h, cfg, false)
	chainAssertSingleLaunch(t, launches, decisions, 101, planPath)
	if launches[0].Agent != worker || !launches[0].Unattended || !launches[0].RequireExecutable {
		t.Fatalf("implementation launched %+v, want unattended %s", launches[0], worker)
	}
	if worker != "codex" {
		return
	}

	// Simulate the worker's strict pickup and drift between gates.
	_, check, err := pipeline.CheckPlan(pipeline.PlanCheckOpts{ID: "101", RepoRoot: h.local, RepoSlug: h.repo, RequireAuthorized: true})
	if err != nil || check.Plan == nil || check.Plan.AuthorizedSHA256 != auth.PlanSHA256 ||
		check.Plan.TicketID != 101 || len(check.Paths) != 1 || check.Paths[0] != planPath || len(check.PipelineWarnings) != 0 {
		t.Fatalf("pickup = %+v, err = %v", check, err)
	}
	t.Setenv(pipeline.AttendedEnv, "0")
	// Ordinary unattended --approve rechecks policy before transition.
	opts.Stage, opts.Approve = "plan", true
	opts.Policy = h.planPolicy
	if change == "policy" {
		h.commitAndPushConfig(`{"planning":{"autonomy":"lean"},"security":{"sensitivePaths":["feature.txt"]}}`)
		if _, err := pipeline.Run(opts); err == nil || !strings.Contains(err.Error(), pipeline.ErrAuthorizationHeld.Error()) {
			t.Fatalf("approval with newly sensitive path = %v, want hold", err)
		}
		return
	}
	if _, err := pipeline.Run(opts); err != nil {
		t.Fatal(err)
	}
	opts.Stage, opts.Approve, opts.UseAuthorization = "execute", false, check.Plan.AuthorizedSHA256
	if change == "plan" {
		if err := os.WriteFile(planPath, append(chainReadFile(t, planPath), '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pipeline.Run(opts); err == nil || !strings.Contains(err.Error(), pipeline.ErrAuthorizationChanged.Error()) {
			t.Fatalf("execute after plan edit = %v, want changed-plan refusal", err)
		}
		return
	}
	if _, err := pipeline.Run(opts); err != nil {
		t.Fatalf("execute unchanged plan: %v", err)
	}
}

func TestCodexPickupRequiresCurrentAuthorizationEvenOnResume(t *testing.T) {
	in := baseInputs()
	in.Config = dispatchTestConfig()
	in.Config.Repos[0].ImplementAgent = []byte(`"codex"`)
	withStage(&in, 0, pipeline.StageExecuted)
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionDispatch, "dispatch", "codex"}})
	in.Plans[0].Sha256 = pipeline.PlanFingerprint("edited")
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonAuthorizationChanged, ""}})
	in.Tickets[0].AuthorizationProbe = AuthorizationProbeAbsent
	in.Tickets[0].Authorization = pipeline.Authorization{}
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonAuthorizationUnrecorded, ""}})
	// Legacy client preferences can have whitespace. Run trims the name.
	in.Config = dispatchTestConfig()
	in.Config.DefaultAgent = " codex "
	assertDecisions(t, Decide(in), []wantDecision{{42, ActionSkip, reasonAuthorizationUnrecorded, ""}})
}

func TestCodexPickupWaitsForRelease(t *testing.T) {
	h := newChainHarness(t)
	h.commitAndPushConfig(chainRepoConfigLean)
	h.seedPermission("octocat", "admin")
	cfg := chainConfig(h)
	cfg.Repos[0].Agent = []byte(`"codex"`)
	cfg.Repos[0].ImplementAgent = []byte(`"codex"`)
	path := chainNewPlanFallback(t, h, 101, "pending-human", chainOpenQuestionsPlanBody, chainOpenQuestionHold)
	chainHeldPass(t, h, cfg, 101, chainOpenQuestionHeldReason)
	chainApproveAsHuman(t, h, 101)
	launches, decisions, _ := chainCapturePass(t, h, cfg, false)
	chainAssertSingleLaunch(t, launches, decisions, 101, path)
	if launches[0].Agent != "codex" {
		t.Fatalf("wanted Codex after human release, got %+v", launches[0])
	}
}

func TestRunOnce_SplitClientsKeepStaleHumanReviewHold(t *testing.T) {
	h := newChainHarness(t)
	h.commitAndPushConfig(chainRepoConfigLean)
	h.seedPermission("octocat", "admin")
	chainNewPlanFallback(t, h, 101, "pending-human", chainOpenQuestionsPlanBody, chainOpenQuestionHold)
	cfg := chainSplitClients(chainConfig(h))
	for i := 0; i <= cfg.PlanStalenessTolerance; i++ {
		commitFile(t, h.origin, fmt.Sprintf("advance-%d.txt", i), "advance main past plan tolerance")
	}
	chainHeldPass(t, h, cfg, 101, "plan stale, re-plan blocked: "+chainOpenQuestionHeldReason)
}

func TestRunOnce_SplitClientsReportUnavailableLauncher(t *testing.T) {
	h := newChainHarness(t)
	h.commitAndPushConfig(chainRepoConfigLean)
	h.seedPermission("octocat", "admin")
	h.seedIssue(101, "Trusted ticket", "body", []string{"Refined"}, []string{"octocat"})
	cfg := chainSplitClients(chainConfig(h))
	runCfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(runCfg, []byte(`{"sandbox":false,"agents":{"codex":{"command":"cenci-test-nonexistent-planner"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	controller := &sessionProbeController{t: t, live: map[string]bool{"chain-session": true}}
	// The real launcher runs here (#2122): only gh and git resolve, and no daemon
	// is started.
	restrictPATHToFakes(t, nil)
	requireNoLauncherTool(t)
	stubRunFn(t, func(opts run.Opts, _ run.Controller) error {
		opts.ConfigPath = runCfg
		opts.EnsureDaemon = func() {}
		return run.Run(opts, controller)
	})
	_, log, err := chainRunOnceExpectingError(t, cfg, &GHMutator{}, false)
	if err == nil || !strings.Contains(err.Error(), `planning client "codex": launcher "cenci-test-nonexistent-planner" unavailable`) {
		t.Fatalf("run error = %v, want explicit planner unavailable diagnostic; log: %s", err, log)
	}
	if len(controller.windowSockets) != 0 || containsStr(h.world().Issues[101].Labels, "Working") {
		t.Fatalf("missing client must not launch or claim the issue")
	}
}
