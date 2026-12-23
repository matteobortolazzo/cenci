package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
)

// A duplicate or empty pin must never turn the invocation into an ordinary
// attended approval or an unguarded persist.
type planDigestFlag string

func (d *planDigestFlag) String() string { return string(*d) }

func (d *planDigestFlag) Set(value string) error {
	if *d != "" || !pipeline.IsPlanFingerprint(value) {
		return pipeline.ErrAuthorizationUsage
	}
	*d = planDigestFlag(value)
	return nil
}

// pipelineUsage is the one-line hint printed for every malformed-CLI
// invocation of `cenci pipeline` (unknown/missing stage, missing/non-numeric
// id, unrecognized flag, trailing positional, --approve on a non-plan
// stage, invalid --use-authorization, --authorization off the plan stage, beside --approve or with a value
// outside the closed set, --hold-reason/--hold-match off `--authorization held`
// or with an invalid value) — exit 2, per docs/cli-conventions.md. The hint
// never echoes the rejected value.
const pipelineUsage = "cenci pipeline: usage: cenci pipeline prepare|plan|await-input|execute|review|finalize|reset <id> [--approve | --use-authorization SHA256 | --authorization held|lean|trivial|lean-resumed|lean-decided [--new-plan-sha256 SHA256]] [--hold-reason CODE ...] [--hold-match CODE:PATTERN=LOCATION ...] [--state-dir DIR] [--repo PATH]"

// pipelineStages are the six valid `cenci pipeline` subcommands: the five
// stages from the plan's State Machine Design order, plus "await-input"
// (ticket #826: the unattended planner-escalation stage, target
// waiting_for_input).
var pipelineStages = map[string]bool{
	"prepare":     true,
	"plan":        true,
	"await-input": true,
	"execute":     true,
	"review":      true,
	"finalize":    true,
}

var pipelineIDPattern = regexp.MustCompile(`^\d+$`)

// runPipeline implements `cenci pipeline <stage|verb> <id> [flags]`: the
// first token is either one of the six stage transitions (five unchanged
// from ticket #558, plus "await-input" added by ticket #826), one of ticket
// #559's mechanics verbs (label/worktree/worktree-cleanup/artifact), ticket
// #560's plan-check verb, or ticket #1339's followup verb (deferred-item
// bookkeeping, its own {followup, warnings, errors} result), each with its
// own usage hint and flag set.
// It parses and validates the CLI surface (usage errors exit 2 with a
// one-line stderr hint, per docs/cli-conventions.md), dispatches into
// internal/pipeline's engine, and renders the returned {state, next_actions,
// artifacts, warnings, errors} contract as JSON on stdout. Domain errors
// (invalid transition, ticket not found, etc.) still print the full
// contract and exit 1 — only malformed CLI input exits 2 without ever
// reaching the engine.
func runPipeline(args []string) {
	if len(args) == 0 {
		pipelineUsageExit()
	}
	switch args[0] {
	case "label":
		runPipelineLabel(args[1:])
		return
	case "worktree":
		runPipelineWorktree(args[1:])
		return
	case "worktree-cleanup":
		runPipelineWorktreeCleanup(args[1:])
		return
	case "artifact":
		runPipelineArtifact(args[1:])
		return
	case "plan-check":
		runPipelinePlanCheck(args[1:])
		return
	case "reset":
		runPipelineReset(args[1:])
		return
	case "followup":
		runPipelineFollowup(args[1:])
		return
	}

	stage := args[0]
	if !pipelineStages[stage] {
		pipelineUsageExit()
	}

	rest := args[1:]
	if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
		pipelineUsageExit()
	}
	id := rest[0]
	if !pipelineIDPattern.MatchString(id) {
		pipelineUsageExit()
	}

	fs := flag.NewFlagSet("pipeline "+stage, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	approve := fs.Bool("approve", false, "mark the plan as approved (plan stage only)")
	var useAuthorization, newPlanSHA planDigestFlag
	fs.Var(&useAuthorization, "use-authorization", "advance plan or execute using an existing authorization for this SHA-256")
	fs.Var(&newPlanSHA, "new-plan-sha256", "record the first authorization for these exact plan bytes only")
	authorization := fs.String("authorization", "", "record the plan's authorization kind: held|lean|trivial|lean-resumed|lean-decided (bare plan stage only; not with --approve)")
	// Repeatable; every value is validated together by pipeline.CheckAuthorizationOpts.
	var holdReasons, holdMatches stringSliceFlag
	fs.Var(&holdReasons, "hold-reason", "why the plan is held, repeatable: sensitive-path|destructive-signal|open-question|size|attended|interactive|escalated|inconclusive (with --authorization held only)")
	fs.Var(&holdMatches, "hold-match", "a match behind a sensitive-path or destructive-signal reason, repeatable: <code>:<pattern>=<location> (with --authorization held only)")
	stateDir := fs.String("state-dir", "", "override the pipeline state directory (test hook)")
	repo := fs.String("repo", "", "override the resolved repo root (test hook)")
	if err := fs.Parse(rest[1:]); err != nil {
		pipelineUsageExit()
	}
	if len(fs.Args()) > 0 {
		pipelineUsageExit()
	}
	if *approve && stage != "plan" {
		pipelineUsageExit()
	}
	var authorizationSet, approveSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "authorization" {
			authorizationSet = true
		}
		if f.Name == "approve" {
			approveSet = true
		}
	})
	if useAuthorization != "" && (approveSet || authorizationSet) {
		pipelineUsageExit()
	}
	// An explicit --authorization must name a persistable kind, on the bare
	// plan stage only. human is deliberately outside the set: it is written
	// only by `cenci dispatch approve` or an attended `plan --approve`.
	if authorizationSet && (stage != "plan" || *approve || !pipeline.IsPersistAuthorizationKind(*authorization)) {
		pipelineUsageExit()
	}

	opts := pipeline.Opts{
		Stage:            stage,
		ID:               id,
		Approve:          *approve || (stage == "plan" && useAuthorization != ""),
		UseAuthorization: string(useAuthorization),
		NewPlanSHA256:    string(newPlanSHA),
		Authorization:    *authorization,
		HoldReasons:      holdReasons,
		HoldMatches:      holdMatches,
		RepoRoot:         *repo,
		StateDir:         *stateDir,
	}
	// The hold flags are refused here through the engine's own check, so a bad
	// reason exits 2 before any state is read or written. A refused hold flag's
	// reason goes to stderr first, so the caller's exit-2 retry can tell a refused
	// flag from an old binary that does not know it; the message names the rule and
	// never the rejected value.
	if err := pipeline.CheckAuthorizationOpts(opts); err != nil {
		if len(holdReasons) > 0 || len(holdMatches) > 0 {
			fmt.Fprintf(os.Stderr, "cenci pipeline: %v\n", err)
		}
		pipelineUsageExit()
	}

	out, err := pipeline.Run(opts)

	b, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		fmt.Fprintf(os.Stderr, "cenci pipeline: %v\n", marshalErr)
		os.Exit(1)
	}
	fmt.Println(string(b))

	if err != nil {
		os.Exit(1)
	}
}

// pipelineUsageExit prints pipeline's own usage hint to stderr and exits 2.
// It never emits the stdout JSON contract — that's reserved for domain
// errors reached only after CLI parsing succeeds.
func pipelineUsageExit() {
	fmt.Fprintln(os.Stderr, pipelineUsage)
	os.Exit(2)
}
