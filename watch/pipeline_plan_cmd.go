package main

// `cenci pipeline plan-check <id>` (ticket #560): a thin CLI wrapper around
// pipeline.CheckPlan. It renders the same {state, next_actions, artifacts,
// warnings, errors} contract the other mechanics verbs do, plus the
// decision/plan fields ticket #560 added to pipeline.Output.
//
// Exit-code framing is a DELIBERATE deviation from renderMechanicsOutput's
// blanket "err != nil -> exit 1" (pipeline_mechanics_cmd.go): CheckPlan's
// design intentionally returns a non-nil Go error for the "none" decision
// (no `.plans/<id>-*.md` file yet -- the everyday "proceed with normal
// ticket-mode planning" outcome for most `/cenci:implement <ticket>`
// invocations) and the "multiple" decision (ask the human which plan file to
// use), mirroring pipeline.Run's own ErrTicketNotFound-on-prepare
// precedent: a well-defined, expected-ish domain outcome that still needs a
// non-nil error/errors[] entry for observability, but is NOT a hard-stop
// failure a caller should treat as "something is broken". So this wrapper
// exits 0 for every decision except the "" (unset) decision, which exits 1
// like any other domain error. Decision "" has two distinct sources (#560
// item 8), both genuinely "something needs fixing", never silently
// defaulted: (1) ErrPlanMalformed -- the single matching plan file exists but
// fails front-matter/section/slug validation; (2) a freshness-check failure
// -- planIsStale could not determine whether the plan is stale (an
// unreachable/invalid planCommitSha, a git failure, or a `gh issue view`
// failure/decode/parse error) and refuses to default that unverifiable
// signal to "not stale". Each failure class carries a content-distinct error
// message (rule #446) so callers/tests can tell them apart via
// errors.Is(ErrPlanMalformed) or a message-marker check, even though both
// render as decision "". #884 adds two more sources to the same "" decision,
// per its Q3 (closed decision set, no new plan-check decision string): (3)
// ErrPlanInventoryUnreadable -- the repo's `.plans` directory itself could
// not be fully enumerated (unreadable, or a mid-enumeration partial read),
// so absence can never be proven; (4) ErrPlanIdentityMismatch -- a plan
// file's numeric filename prefix and front-matter ticketId disagree, or the
// front matter carries no ticketId at all (Q4: no legacy exemption). All
// four sources share the same "" decision and exit-1 framing; each is
// detectable via errors.Is and carries a content-distinct message.
// The strict --require-authorized and --dispatch-replan modes clear the
// decision on refusal, including missing and ambiguous plans.
// #1293 adds a `pipeline` object to the output of EVERY decision (including
// ""): the persisted stage, worktreePath, branch, prUrl and prNumber (empty
// ones omitted) plus worktreeRegistered, true only when the recorded worktree
// is a linked, non-detached `git worktree list --porcelain` record on the
// recorded branch. It is purely additive -- decisions, exit codes and every
// other key are unchanged, and an unreadable state file or a failed git call
// only adds a warnings[] entry.
// Usage errors (missing/non-numeric <id>, unrecognized flag, trailing
// positional) still exit 2 with a one-line stderr hint, per
// docs/cli-conventions.md, and never reach pipeline.CheckPlan at all.
//
// Decision/exit-code table (ticket #560, extended by #826):
//
//	resume          exit 0, errors: []   -- plan is valid and fresh
//	stale           exit 0, errors: []   -- plan is valid but stale
//	replan          exit 0, errors: []   -- --replan-requested short-circuit
//	awaiting-input  exit 0, errors: []   -- plan front matter carries
//	                                        status: awaiting-input (#826): a
//	                                        draft persisted by the unattended
//	                                        escalation path, blocked on a
//	                                        human; nil error like
//	                                        resume/stale/replan, so it also
//	                                        exits 0 trivially. The `plan`
//	                                        object also echoes this decision's
//	                                        escalationNonce/escalationCommentId
//	                                        (#849) verbatim -- unvalidated, so
//	                                        a missing/malformed anchor never
//	                                        changes the decision or exit code.
//	                                        Also carries `draft_freshness`
//	                                        (#853): "fresh"/"stale" from a
//	                                        git-only commits-behind check
//	                                        (no gh round-trip), or "unknown"
//	                                        for an unverifiable baseline
//	                                        (empty/malformed planCommitSha, or
//	                                        a CommitsBehind failure) -- an
//	                                        "unknown" freshness adds one
//	                                        warnings[] entry but never changes
//	                                        the decision or exit code; the
//	                                        consuming skill treats "unknown"
//	                                        exactly like "stale"
//	none            exit 0, errors: [_]  -- no .plans/<id>-*.md match yet
//	multiple        exit 0, errors: [_]  -- 2+ claims, ambiguous (#884: now
//	                                        also covers identity-based
//	                                        duplicate claims, with errors[]
//	                                        naming every claiming path)
//	"" (unset)      exit 1, errors: [_]  -- ErrPlanMalformed, a
//	                                        freshness-check failure, an
//	                                        unreadable/partial `.plans`
//	                                        inventory (#884:
//	                                        ErrPlanInventoryUnreadable), or a
//	                                        filename/front-matter ticket
//	                                        identity mismatch (#884:
//	                                        ErrPlanIdentityMismatch)
import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
)

const pipelinePlanCheckUsage = "cenci pipeline plan-check: usage: cenci pipeline plan-check <id> " +
	"[--replan-requested|--dispatch-replan|--require-authorized] [--repo-slug OWNER/REPO] [--state-dir DIR] [--repo PATH]"

func pipelinePlanCheckUsageExit() {
	fmt.Fprintln(os.Stderr, pipelinePlanCheckUsage)
	os.Exit(2)
}

// runPipelinePlanCheck implements `cenci pipeline plan-check <id>
// [--replan-requested|--dispatch-replan|--require-authorized] [--repo-slug O/R] [--state-dir DIR] [--repo PATH]`.
func runPipelinePlanCheck(rest []string) {
	id := mechanicsID(rest, pipelinePlanCheckUsageExit)

	fs := flag.NewFlagSet("pipeline plan-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	replanRequested := fs.Bool("replan-requested", false, "short-circuit straight to the replan decision, skipping freshness")
	dispatchReplan := fs.Bool("dispatch-replan", false, "require a stale, authorized plan with no recorded execution before dispatched re-planning")
	requireAuthorized := fs.Bool("require-authorized", false, "require one planned file authorized for its exact bytes and return its SHA-256")
	repoSlug := fs.String("repo-slug", "", "override the resolved owner/repo gh target (test hook)")
	stateDir := fs.String("state-dir", "", "override the pipeline state directory (test hook)")
	repo := fs.String("repo", "", "override the resolved repo root (test hook)")
	if err := fs.Parse(rest[1:]); err != nil {
		pipelinePlanCheckUsageExit()
	}
	if len(fs.Args()) > 0 || (*replanRequested && *dispatchReplan) || (*requireAuthorized && (*dispatchReplan || *replanRequested)) {
		pipelinePlanCheckUsageExit()
	}

	state, check, err := pipeline.CheckPlan(pipeline.PlanCheckOpts{
		ID:                id,
		ReplanRequested:   *replanRequested,
		DispatchReplan:    *dispatchReplan,
		RequireAuthorized: *requireAuthorized,
		RepoRoot:          *repo,
		StateDir:          *stateDir,
		RepoSlug:          *repoSlug,
	})

	artifacts := check.Paths
	if artifacts == nil {
		artifacts = []string{}
	}
	out := pipeline.Output{
		State:          string(state.Stage),
		NextActions:    pipeline.NextActionsFor(state.Stage),
		Artifacts:      artifacts,
		Warnings:       []string{},
		Errors:         []string{},
		Decision:       check.Decision,
		Plan:           check.Plan,
		DraftFreshness: check.DraftFreshness,
		Pipeline:       &check.Pipeline,
	}
	if err != nil {
		out.Errors = []string{err.Error()}
	}
	// #853: an "unknown" draft freshness means the git-only staleness check
	// could not verify a baseline (empty/malformed planCommitSha, or a
	// CommitsBehind failure) -- surfaced as a warning, not an error, since
	// the decision/exit code are unaffected (see this file's decision table
	// above): the consuming skill treats "unknown" exactly like "stale".
	//
	// Review fix: the empty/malformed-sha cases keep this exact wording
	// unchanged -- they're already self-explanatory. A genuine
	// CommitsBehind failure (unreachable sha, transient git error,
	// corrupted worktree) additionally carries check.DraftFreshnessErr, so
	// that case's underlying error is appended rather than silently
	// discarded, matching this same file's sibling planIsStale/dispatch.go
	// convention of propagating that error class in full.
	if check.Decision == "awaiting-input" && check.DraftFreshness == "unknown" {
		warning := "draft freshness unknown: planCommitSha is empty, malformed, or unreachable in git -- treated as stale"
		if check.DraftFreshnessErr != "" {
			warning += fmt.Sprintf(" (commits-behind check failed: %s)", check.DraftFreshnessErr)
		}
		out.Warnings = append(out.Warnings, warning)
	}
	// #1293: append advisory failures from building the pipeline object.
	// Strict modes already rejected any state read error in CheckPlan.
	out.Warnings = append(out.Warnings, check.PipelineWarnings...)

	b, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		fmt.Fprintf(os.Stderr, "cenci pipeline: %v\n", marshalErr)
		os.Exit(1)
	}
	fmt.Println(string(b))

	// A refused check clears the decision. Plain "none" and "multiple"
	// also carry errors[] but remain normal continuation branches.
	if err != nil && check.Decision == "" {
		os.Exit(1)
	}
}
