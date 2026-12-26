package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/pipeline"
)

// runPlanning implements `cenci planning` (#1086): a new top-level noun,
// alongside dispatch/automerge, for planning switches and reads. It routes to
// the "attended" subverb, mirroring the two-level shape `cenci dispatch
// plan-refined` uses -- planning is a distinct top-level noun (not `cenci
// dispatch attended`) because the flag is not dispatch-scoped: the flow-side
// consumption ticket reads it too -- to "sensitive-exemptions" (#1621), to
// "generated-paths" (#1708) and to "eligibility" (#1847).
func runPlanning(args []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "attended":
			runPlanningAttended(args[1:])
			return
		case "sensitive-exemptions":
			runPlanningSensitiveExemptions(args[1:])
			return
		case "generated-paths":
			runPlanningGeneratedPaths(args[1:])
			return
		case "eligibility":
			runPlanningEligibility(args[1:])
			return
		default:
			fmt.Fprintf(os.Stderr, "cenci planning: unknown subcommand %q: expected %s\n", args[0], planningSubcommands)
			os.Exit(2)
		}
	}
	fmt.Fprintf(os.Stderr, "cenci planning: expected a subcommand: %s\n", planningSubcommands)
	os.Exit(2)
}

// planningSubcommands is the list the no-subcommand hint and the
// unknown-subcommand error both end with, so the two can never disagree.
const planningSubcommands = "attended, sensitive-exemptions, generated-paths or eligibility"

// planningEligibilityUsage ends every usage error of `cenci planning
// eligibility`. It never echoes a rejected value.
const planningEligibilityUsage = "cenci planning eligibility: usage: cenci planning eligibility <id> --authorization lean|trivial|lean-resumed|lean-decided --plan-file .plans/NAME --json [--repo PATH] [--state-dir DIR]"

// runPlanningEligibility implements `cenci planning eligibility` (#1847): the
// read-only verdict `cenci pipeline plan --authorization` would compute for one
// named plan file (pipeline.PreviewEligibility). The id comes first and --json
// is required. Exit 0 whenever the verdict was written, `held` included, 1 on a
// path or read failure with nothing on stdout, 2 on a usage error.
func runPlanningEligibility(args []string) {
	const prefix = "cenci planning eligibility"
	usageExit := func() {
		fmt.Fprintln(os.Stderr, planningEligibilityUsage)
		os.Exit(2)
	}
	if len(args) == 0 || !pipelineIDPattern.MatchString(args[0]) {
		usageExit()
	}

	fs := flag.NewFlagSet("eligibility", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	kind := fs.String("authorization", "", "the autonomous kind to pre-evaluate")
	planFile := fs.String("plan-file", "", "the plan file or resume candidate under .plans")
	jsonOut := fs.Bool("json", false, "print the result as JSON (required)")
	stateDir := fs.String("state-dir", "", "override the pipeline state directory (test hook)")
	repo := fs.String("repo", "", "override the resolved repo root (test hook)")
	if err := fs.Parse(args[1:]); err != nil || len(fs.Args()) > 0 || !*jsonOut {
		usageExit()
	}
	var planFileSet bool
	fs.Visit(func(f *flag.Flag) { planFileSet = planFileSet || f.Name == "plan-file" })
	if !planFileSet || !pipeline.IsPersistAuthorizationKind(*kind) || *kind == string(pipeline.AuthorizationHeld) {
		usageExit()
	}

	preview, err := pipeline.PreviewEligibility(pipeline.Opts{
		ID:            args[0],
		Authorization: *kind,
		Attended:      resolveAttended(prefix),
		Policy:        planPolicySource(prefix),
		RepoRoot:      *repo,
		StateDir:      *stateDir,
	}, *planFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
		os.Exit(1)
	}
	data, err := json.Marshal(preview)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "%s: writing result: %v\n", prefix, err)
		os.Exit(1)
	}
}

// runPlanningGeneratedPaths implements `cenci planning generated-paths
// [--dir PATH] --json` (#1708): it prints the repo's sizing.generatedPaths as
// read at the default-branch tip confirmed against the remote during this call
// (dispatch.ResolveGeneratedPaths). Flags and exit codes mirror
// runPlanningSensitiveExemptions: --json is required; exit 0 whenever the JSON
// was written, whatever its status (a failed read is a status, not a CLI
// failure: the caller treats every non-ok status as "no globs"), 1 when the
// JSON could not be written, 2 on a usage error.
func runPlanningGeneratedPaths(args []string) {
	const prefix = "cenci planning generated-paths"
	fs := flag.NewFlagSet("generated-paths", flag.ExitOnError)
	dir := fs.String("dir", ".", "repo directory (default: current directory)")
	jsonOut := fs.Bool("json", false, "print the result as JSON (required)")
	_ = fs.Parse(args)

	rejectExtra(prefix, fs.Args())
	if !*jsonOut {
		fmt.Fprintf(os.Stderr, "%s: --json is required (usage: %s [--dir PATH] --json)\n", prefix, prefix)
		os.Exit(2)
	}

	data, err := json.Marshal(dispatch.ResolveGeneratedPaths(*dir))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "%s: writing result: %v\n", prefix, err)
		os.Exit(1)
	}
}

// runPlanningSensitiveExemptions implements `cenci planning sensitive-exemptions
// [--dir PATH] --json` (#1621): it prints the repo's
// security.sensitivePathExemptions as read at the default-branch tip confirmed
// against the remote during this call (dispatch.ResolveSensitiveExemptions).
// --json is required; the output is one JSON object. Exit 0 whenever the JSON
// was written, whatever its status (a failed read is a status, not a CLI
// failure: the caller treats every non-ok status as "no exemptions"), 1 when
// the JSON could not be written, 2 on a usage error.
func runPlanningSensitiveExemptions(args []string) {
	const prefix = "cenci planning sensitive-exemptions"
	fs := flag.NewFlagSet("sensitive-exemptions", flag.ExitOnError)
	dir := fs.String("dir", ".", "repo directory (default: current directory)")
	jsonOut := fs.Bool("json", false, "print the result as JSON (required)")
	_ = fs.Parse(args)

	rejectExtra(prefix, fs.Args())
	if !*jsonOut {
		fmt.Fprintf(os.Stderr, "%s: --json is required (usage: %s [--dir PATH] --json)\n", prefix, prefix)
		os.Exit(2)
	}

	data, err := json.Marshal(dispatch.ResolveSensitiveExemptions(*dir))
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prefix, err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(append(data, '\n')); err != nil {
		fmt.Fprintf(os.Stderr, "%s: writing result: %v\n", prefix, err)
		os.Exit(1)
	}
}

// runPlanningAttended implements `cenci planning attended on|off|status`
// (#1086): the CLI writer/reader for the fleet-wide planning.attended
// narrowing switch, mirroring runDispatchPlanRefined's shape exactly. All
// three verbs print the same resolved state; on/off persist the toggle
// first. status prints the fleet flag, the repo's planning.autonomy verdict
// (QueryRepoAutonomy: the tracking-ref value as of the last fetch, not
// confirmed against the remote; unnarrowed), dispatch's own
// planRefined flag, and the three-factor combined verdict (Q1: attended +
// planRefined + repo autonomy) -- the same shape `cenci dispatch plan-refined
// status` prints, so the two commands can never disagree.
func runPlanningAttended(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "cenci planning attended: expected a subcommand: on, off, or status")
		os.Exit(2)
	}
	verb := args[0]

	fs := flag.NewFlagSet("attended "+verb, flag.ExitOnError)
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	dir := fs.String("dir", ".", "repo directory for the autonomy verdict (default: current directory)")
	jsonOut := fs.Bool("json", false, "print result as JSON")
	_ = fs.Parse(args[1:])

	rejectExtra("cenci planning attended", fs.Args())

	switch verb {
	case "on":
		if err := dispatch.SetPlanningAttended(*configPath, true); err != nil {
			fmt.Fprintf(os.Stderr, "cenci planning attended: %v\n", err)
			os.Exit(1)
		}
	case "off":
		if err := dispatch.SetPlanningAttended(*configPath, false); err != nil {
			fmt.Fprintf(os.Stderr, "cenci planning attended: %v\n", err)
			os.Exit(1)
		}
	case "status":
		// no mutation; just resolve and print below.
	default:
		fmt.Fprintf(os.Stderr, "cenci planning attended: unknown subcommand %q\n", verb)
		os.Exit(2)
	}

	resolvedPath, err := dispatch.ResolveConfigPath(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci planning attended: %v\n", err)
		os.Exit(1)
	}
	attended, err := dispatch.QueryPlanningAttended(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci planning attended: %v\n", err)
		os.Exit(1)
	}
	planRefined, err := dispatch.QueryPlanRefined(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci planning attended: %v\n", err)
		os.Exit(1)
	}

	// Repo fields only render when --dir resolves to a git repo with an
	// origin remote -- status must work from anywhere. Mirrors
	// runDispatchPlanRefined's own identity/autonomy probing exactly.
	var repoName string
	var autonomy dispatch.RepoAutonomy
	if identity, derr := dispatch.DetectRepoIdentity(*dir); derr == nil {
		repoName = identity.Repo
		autonomy = dispatch.QueryRepoAutonomy(*dir, identity.Repo)
	}

	if *jsonOut {
		out := struct {
			Attended     bool   `json:"attended"`
			Config       string `json:"config"`
			Repo         string `json:"repo,omitempty"`
			RepoAutonomy string `json:"repo_autonomy,omitempty"`
			Authorized   *bool  `json:"authorized,omitempty"`
			PlanRefined  bool   `json:"plan_refined"`
		}{Attended: attended, Config: resolvedPath, PlanRefined: planRefined}
		if repoName != "" {
			authorized := planningAttendedAuthorized(attended, planRefined, autonomy)
			out.Repo = repoName
			out.RepoAutonomy = string(autonomy)
			out.Authorized = &authorized
		}
		data, err := json.Marshal(out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cenci planning attended: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(data))
		return
	}

	attendedStr := "disabled"
	if attended {
		attendedStr = "enabled"
	}
	fmt.Printf("Attended mode (planning.attended): %s (config: %s)\n", attendedStr, resolvedPath)
	if !attended {
		fmt.Printf("  enable with: cenci planning attended on\n")
	}
	if repoName != "" {
		fmt.Printf("  repo: %s\n", repoName)
		fmt.Printf("  repo autonomy (planning.autonomy @ origin/<default>, as of last fetch): %s\n", autonomy)
		fmt.Printf("  plan-refined (dispatch.planRefined): %v\n", planRefined)
		if planningAttendedAuthorized(attended, planRefined, autonomy) {
			fmt.Printf("  authorized: yes — Refined tickets here are picked up for unattended planning\n")
		} else {
			fmt.Printf("  authorized: no — needs attended off, the fleet plan-refined flag on, and planning.autonomy \"lean\" committed on origin/<default>\n")
		}
	}
}

// planningAttendedAuthorized computes the three-factor combined verdict
// (#1086, Q1): attended, dispatch.planRefined, and the repo's own committed
// planning.autonomy must ALL agree for an unattended planning pickup to
// actually fire -- attended being on always suppresses it regardless of the
// other two, so this can never disagree with runDispatchPlanRefined's own
// authorized computation.
func planningAttendedAuthorized(attended, planRefined bool, autonomy dispatch.RepoAutonomy) bool {
	return !attended && planRefined && autonomy == dispatch.RepoAutonomyLean
}
