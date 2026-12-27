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
	h := newChainHarness(t)
	h.commitAndPushConfig(chainRepoConfigLean)
	h.seedPermission("octocat", "admin")
	h.seedIssue(101, "Small trusted ticket", "body", []string{"Refined", "agent:claude"}, []string{"octocat"})
	cfg := chainSplitClients(chainConfig(h))
	path := filepath.Join(t.TempDir(), "fleet.json")
	writeChainDispatchConfigFile(t, path, cfg)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	launches, decisions, _ := chainCapturePass(t, h, cfg, false)
	if len(launches) != 1 || launches[0].Agent != "codex" || launches[0].Ticket != "101 --plan-only" || !launches[0].Unattended {
		t.Fatalf("planning launches = %+v, decisions = %+v, want unattended Codex plan-only", launches, decisions)
	}
	opts := pipeline.Opts{Stage: "prepare", ID: "101", RepoRoot: h.local}
	if _, err := pipeline.Run(opts); err != nil {
		t.Fatal(err)
	}
	planPath := writeChainPlan(t, h.local, 101, [][2]string{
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
	if launches[0].Agent != "claude" || !launches[0].Unattended {
		t.Fatalf("implementation launched %+v, want unattended Claude", launches[0])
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
