package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

func runDispatch(args []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "enroll":
			runDispatchEnroll(args[1:])
			return
		case "unenroll":
			runDispatchUnenroll(args[1:])
			return
		case "status":
			runDispatchStatus(args[1:])
			return
		case "loop":
			runDispatchLoop(args[1:])
			return
		case "plan-refined":
			runDispatchPlanRefined(args[1:])
			return
		case "approve":
			runDispatchApprove(args[1:])
			return
		default:
			// A stale/rebuilt binary invoked with a typo'd verb (e.g. "statas")
			// must never silently fall through to a real dispatch pass: Go's
			// flag parser stops at the first positional and would otherwise
			// discard everything after it, including --json/--dir.
			fmt.Fprintf(os.Stderr, "cenci dispatch: unknown subcommand %q\n", args[0])
			os.Exit(2)
		}
	}

	fs := flag.NewFlagSet("dispatch", flag.ExitOnError)
	once := fs.Bool("once", false, "run a single dispatch pass then exit (default)")
	interval := fs.Duration("interval", 0, "run continuously on this interval (e.g. 5m); mutually exclusive with --once")
	dryRun := fs.Bool("dry-run", false, "print the decision table without dispatching (--dry-run cannot be combined with --interval; use --dry-run --once for a single preview pass)")
	reconcile := fs.Bool("reconcile", false, "run a single failure-reconciliation pass instead of a dispatch pass (cron path)")
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	model := fs.String("model", "", "model override for every session dispatched this pass (overrides config.json dispatch.model / agents.*.model)")
	_ = fs.Parse(args)

	// Any positional left after flag parsing is unexpected: the flag parser
	// stops at the first non-flag token, so a trailing typo or stray argument
	// would otherwise be silently swallowed along with any flags after it.
	rejectExtra("cenci dispatch", fs.Args())

	// A continuous dry run is unsupported (#1464): RunLoop reloads config and
	// runs real passes on every tick, so --dry-run with --interval used to do
	// real work. --once and --reconcile each pick a single pass and --interval 0
	// means no interval, so those combinations stay valid. Rejected here, after
	// parsing and before LoadConfig, so nothing has been read or run yet.
	if *dryRun && *interval > 0 && !*once && !*reconcile {
		fmt.Fprintln(os.Stderr, "cenci dispatch: --dry-run cannot be combined with --interval (continuous dry-run is not supported); use --dry-run --once for a single preview pass")
		os.Exit(2)
	}

	cfg, err := dispatch.LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch: %v\n", err)
		os.Exit(1)
	}
	if *model != "" {
		cfg.Model = *model
	}

	// --reconcile runs the recovery pass once (cron path). It is independent of
	// the dispatch/loop flags.
	if *reconcile {
		if _, err := dispatch.RunReconcileOnce(cfg, &dispatch.GHMutator{}, *dryRun, os.Stdout, dispatch.NewStateStore("")); err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch: %v\n", err)
			os.Exit(1)
		}
		return
	}

	ctrl := &tmux.ExecClient{}
	// --interval self-loops; otherwise a single pass. --once wins if both given.
	if *interval > 0 && !*once {
		if err := dispatch.RunLoop(*configPath, ctrl, &dispatch.GHMutator{}, *interval, os.Stdout, *model); err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if _, err := dispatch.RunOnce(cfg, ctrl, &dispatch.GHMutator{}, *dryRun, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch: %v\n", err)
		os.Exit(1)
	}
}

func runDispatchEnroll(args []string) {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	dir := fs.String("dir", ".", "repo directory to enroll (default: current directory)")
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	session := fs.String("session", "", "tmux session this repo's dispatches should target (optional; omit to preserve any existing value)")
	_ = fs.Parse(args)

	sessionSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "session" {
			sessionSet = true
		}
	})

	trimmedSession := strings.TrimSpace(*session)
	if sessionSet && trimmedSession == "" {
		fmt.Fprintln(os.Stderr, "cenci dispatch enroll: --session must not be empty or whitespace-only")
		os.Exit(2)
	}

	identity, err := dispatch.DetectRepoIdentity(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch enroll: %v\n", err)
		os.Exit(1)
	}

	changed, effective, err := dispatch.EnrollRepo(*configPath, identity, trimmedSession)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch enroll: %v\n", err)
		os.Exit(1)
	}

	verb := "Enrolled"
	if !changed {
		verb = "Already enrolled"
	}

	if effective != "" {
		fmt.Printf("%s %s (%s) → session %s\n", verb, identity.Repo, identity.Dir, effective)
		return
	}

	// #927/#933: repos[].session is required before this repo's dispatches
	// can spawn anywhere -- warn whenever the resulting entry's session is
	// still empty, driven by that resulting state rather than by whether
	// --session was passed on this invocation, so it fires on both the
	// fresh-enrollment and the idempotent "already enrolled" paths above.
	// ResolveConfigPath errors fall back to the raw --config value (or its
	// default) for display purposes only -- the warning itself still
	// prints. Any resolution failure is also surfaced to stderr (non-fatal)
	// so it is traceable rather than silently swallowed. Exit stays 0: this
	// is output-only, never a write.
	resolvedPath, perr := dispatch.ResolveConfigPath(*configPath)
	if perr != nil {
		resolvedPath = *configPath
		fmt.Fprintf(os.Stderr, "cenci dispatch enroll: resolving config path: %v\n", perr)
	}
	fmt.Printf("%s %s (%s); no tmux session set -- dispatch will skip this repo until you run: cenci dispatch enroll --session <name> (config: %s)\n",
		verb, identity.Repo, identity.Dir, resolvedPath)
}

func runDispatchUnenroll(args []string) {
	fs := flag.NewFlagSet("unenroll", flag.ExitOnError)
	dir := fs.String("dir", ".", "repo directory to unenroll (default: current directory)")
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	repo := fs.String("repo", "", "repo (owner/name) to unenroll, bypassing git detection")
	_ = fs.Parse(args)

	dirSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "dir" {
			dirSet = true
		}
	})

	if *repo != "" && dirSet {
		fmt.Fprintln(os.Stderr, "cenci dispatch unenroll: --repo and --dir are mutually exclusive")
		os.Exit(2)
	}

	var target string
	if *repo != "" {
		target = *repo
	} else {
		identity, err := dispatch.DetectRepoIdentity(*dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch unenroll: %v\n", err)
			os.Exit(1)
		}
		target = identity.Repo
	}

	changed, err := dispatch.UnenrollRepo(*configPath, target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch unenroll: %v\n", err)
		os.Exit(1)
	}
	if changed {
		fmt.Printf("Unenrolled %s\n", target)
	} else {
		fmt.Printf("Not enrolled: %s\n", target)
	}
}

func runDispatchStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dir := fs.String("dir", ".", "repo directory to query (default: current directory)")
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	jsonOut := fs.Bool("json", false, "print result as JSON")
	_ = fs.Parse(args)

	identity, err := dispatch.DetectRepoIdentity(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch status: %v\n", err)
		os.Exit(1)
	}

	enrollment, err := dispatch.QueryEnrollment(*configPath, identity.Repo)
	if err != nil {
		if !*jsonOut {
			fmt.Println("mode: not ready (config unreadable)")
		}
		fmt.Fprintf(os.Stderr, "cenci dispatch status: %v\n", err)
		os.Exit(1)
	}
	if !enrollment.Enrolled {
		enrollment.Dir = identity.Dir
	}

	// memoryHeadroom (#1290) is fleet-wide, so it is reported for a repo that
	// is not enrolled too. An invalid value is the same LoadConfig error the
	// dispatch loop pauses on, so surface it instead of a confident status.
	cfg, err := dispatch.LoadConfig(*configPath)
	if err != nil {
		if !*jsonOut {
			fmt.Println("mode: not ready (config unreadable)")
		}
		fmt.Fprintf(os.Stderr, "cenci dispatch status: %v\n", err)
		os.Exit(1)
	}

	// Machine-local pickup filters (#1385): read from the selected user config
	// only (LoadConfig never consults a committed .cenci/config.json). A repo
	// that is not enrolled, or has no filters, is unrestricted.
	filter := dispatch.FilterForRepo(cfg.Repos, enrollment.Repo)

	if *jsonOut {
		out := struct {
			Repo           string              `json:"repo"`
			Dir            string              `json:"dir"`
			Enrolled       bool                `json:"enrolled"`
			Session        string              `json:"session"`
			Loop           watch.DispatchState `json:"loop"`
			MemoryHeadroom int                 `json:"memoryHeadroom"`
			ConfigPath     string              `json:"configPath"`
			Filters        statusFilters       `json:"filters"`
		}{
			Repo:           enrollment.Repo,
			Dir:            enrollment.Dir,
			Enrolled:       enrollment.Enrolled,
			Session:        enrollment.Session,
			Loop:           dispatch.ResolveDispatchState(*configPath, watch.DefaultSocketPath(), os.Stderr),
			MemoryHeadroom: cfg.MemoryHeadroom,
			ConfigPath:     cfg.Path,
			Filters:        newStatusFilters(filter),
		}
		data, err := json.Marshal(out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch status: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(data))
		return
	}

	switch {
	case !enrollment.Enrolled:
		fmt.Printf("Not enrolled: %s\n", enrollment.Repo)
	case enrollment.Session != "":
		fmt.Printf("Enrolled %s (%s) → session %s\n", enrollment.Repo, enrollment.Dir, enrollment.Session)
	default:
		fmt.Printf("Enrolled %s (%s); no tmux session set\n", enrollment.Repo, enrollment.Dir)
	}
	if cfg.MemoryHeadroom == 0 {
		fmt.Println("Memory headroom: disabled")
	} else {
		fmt.Printf("Memory headroom: %d%%\n", cfg.MemoryHeadroom)
	}
	fmt.Println(renderDailyQuotaLine(cfg.DailyQuota, capacity.NewLedger(capacity.Dir(), capacity.Options{}), time.Now()))
	fmt.Print(renderCapacityLines(dispatch.ReadCapacityStatus(cfg)))
	fmt.Print(renderFilterLines(filter))
	fmt.Print(renderDefaultHoldsLine(filter))
	printRepoModes(os.Stdout, cfg)
	fmt.Printf("Config: %s\n", cfg.Path)
}

// renderDailyQuotaLine renders the human `dailyQuota:` status line (#1566):
// `dailyQuota: off` when no quota is set (the store is not touched), else
// `dailyQuota: N per local day (used X)` from the count the next admission will
// use (capacity.(*Ledger).DailyUsed: no lock, nothing created), or `dailyQuota:
// N per local day (daily quota state unreadable: <reason>)` when the persisted
// state cannot be read. The status verb reports the state and still exits 0; the
// --json output is unchanged.
func renderDailyQuotaLine(limit *int, ledger *capacity.Ledger, now time.Time) string {
	if limit == nil {
		return "dailyQuota: off"
	}
	used, err := ledger.DailyUsed(now)
	if err != nil {
		return fmt.Sprintf("dailyQuota: %d per local day (daily quota state unreadable: %s)", *limit, err)
	}
	return fmt.Sprintf("dailyQuota: %d per local day (used %d)", *limit, used)
}

// renderCapacityLines renders the human capacity lines (#1469): `capacity:
// <used>/<total> slots`, then one `capacity <owner/repo>: <used>/<cap> slots` line
// per repo with a repo cap. The counts come from the admission ledger's own
// accounting (dispatch.ReadCapacityStatus: a lock-free Peek that creates nothing,
// the daemon snapshot and the orphan count). When one of them is unavailable the
// count is `?` and the line carries the concrete reason in parentheses, for example
// `capacity: ?/3 slots (capacity observation unavailable: daemon snapshot)`; the
// status verb still exits 0 and the --json output is unchanged. When
// dispatch.repairReserve is above 0 (#1714) the machine line, in both variants,
// adds `, <K> reserved for repairs` after the slot count, for example `capacity:
// 2/3 slots, 1 reserved for repairs`; the repo lines and a K of 0 print as before.
func renderCapacityLines(st dispatch.CapacityStatus) string {
	var b strings.Builder
	reserved := ""
	if st.Reserved > 0 {
		reserved = fmt.Sprintf(", %d reserved for repairs", st.Reserved)
	}
	if st.Err != "" {
		fmt.Fprintf(&b, "capacity: ?/%d slots%s (%s)\n", st.Total, reserved, st.Err)
	} else {
		fmt.Fprintf(&b, "capacity: %d/%d slots%s\n", st.Used, st.Total, reserved)
	}
	for _, r := range st.Repos {
		if r.Known {
			fmt.Fprintf(&b, "capacity %s: %d/%d slots\n", r.Repo, r.Used, r.Cap)
		} else {
			fmt.Fprintf(&b, "capacity %s: ?/%d slots (%s)\n", r.Repo, r.Cap, r.Err)
		}
	}
	return b.String()
}

// statusFilters is the `filters` object of `dispatch status --json` (#1385):
// restricted plus the four lists, always arrays and never null. DefaultHolds
// (#1783) lists the default-held labels still held after positive-filter
// releases; the fixed parent rule is not listed.
type statusFilters struct {
	Restricted   bool     `json:"restricted"`
	Milestones   []int    `json:"milestones"`
	LabelsAll    []string `json:"labelsAll"`
	LabelsAny    []string `json:"labelsAny"`
	LabelsNone   []string `json:"labelsNone"`
	DefaultHolds []string `json:"defaultHolds"`
}

func newStatusFilters(f dispatch.RepoFilter) statusFilters {
	s := statusFilters{
		Restricted:   f.Restricted(),
		Milestones:   make([]int, 0, len(f.Milestones)),
		LabelsAll:    make([]string, 0, len(f.LabelsAll)),
		LabelsAny:    make([]string, 0, len(f.LabelsAny)),
		LabelsNone:   make([]string, 0, len(f.LabelsNone)),
		DefaultHolds: dispatch.DefaultHolds(f),
	}
	s.Milestones = append(s.Milestones, f.Milestones...)
	s.LabelsAll = append(s.LabelsAll, f.LabelsAll...)
	s.LabelsAny = append(s.LabelsAny, f.LabelsAny...)
	s.LabelsNone = append(s.LabelsNone, f.LabelsNone...)
	return s
}

// renderDefaultHoldsLine renders the human `Default holds:` line (#1783): the
// labels still held for the repo after positive-filter releases, quoted in the
// `%q` slice style of renderFilterLines, plus the fixed parent rule, for example
// `Default holds: labels ["Manual" "Host" "Followup" "epic"], parents with
// sub-issues`. When every label is released the line is `Default holds: parents
// with sub-issues`.
func renderDefaultHoldsLine(f dispatch.RepoFilter) string {
	held := dispatch.DefaultHolds(f)
	if len(held) == 0 {
		return "Default holds: parents with sub-issues\n"
	}
	return fmt.Sprintf("Default holds: labels %q, parents with sub-issues\n", held)
}

// renderFilterLines renders the human `Filters:` lines: `Filters: unrestricted`,
// or one line per configured dimension in the fixed order milestones, labelsAll,
// labelsAny, labelsNone (milestones as numbers, labels quoted).
func renderFilterLines(f dispatch.RepoFilter) string {
	if !f.Restricted() {
		return "Filters: unrestricted\n"
	}
	var b strings.Builder
	if len(f.Milestones) > 0 {
		fmt.Fprintf(&b, "Filters: milestones %v\n", f.Milestones)
	}
	if len(f.LabelsAll) > 0 {
		fmt.Fprintf(&b, "Filters: labelsAll %q\n", f.LabelsAll)
	}
	if len(f.LabelsAny) > 0 {
		fmt.Fprintf(&b, "Filters: labelsAny %q\n", f.LabelsAny)
	}
	if len(f.LabelsNone) > 0 {
		fmt.Fprintf(&b, "Filters: labelsNone %q\n", f.LabelsNone)
	}
	return b.String()
}

// runDispatchLoop implements `cenci dispatch loop on|off|status`. All
// three verbs resolve and print the current DispatchState via the same
// socket-first/config-fallback path (dispatch.ResolveDispatchState); on/off
// additionally persist the toggle to config.json first. Default output is
// human-readable; --json prints the raw DispatchState.
func runDispatchLoop(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "cenci dispatch loop: expected a subcommand: on, off, or status")
		os.Exit(2)
	}
	verb := args[0]

	fs := flag.NewFlagSet("loop "+verb, flag.ExitOnError)
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	jsonOut := fs.Bool("json", false, "print result as JSON")
	_ = fs.Parse(args[1:])

	rejectExtra("cenci dispatch loop", fs.Args())

	switch verb {
	case "on":
		if err := dispatch.SetLoopEnabled(*configPath, true); err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch loop: %v\n", err)
			os.Exit(1)
		}
	case "off":
		if err := dispatch.SetLoopEnabled(*configPath, false); err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch loop: %v\n", err)
			os.Exit(1)
		}
	case "status":
		// no mutation; just resolve and print below.
	default:
		fmt.Fprintf(os.Stderr, "cenci dispatch loop: unknown subcommand %q\n", verb)
		os.Exit(2)
	}

	state := dispatch.ResolveDispatchState(*configPath, watch.DefaultSocketPath(), os.Stderr)

	if *jsonOut {
		data, err := json.Marshal(state)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch loop: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(data))
		return
	}

	fmt.Print(renderDispatchState(state))
}

// runDispatchPlanRefined implements `cenci dispatch plan-refined
// on|off|status` (#964): the CLI writer/reader for the fleet-wide
// dispatch.planRefined planning-pickup switch, mirroring runDispatchLoop's
// shape. All three verbs print the same resolved state; on/off persist the
// toggle first. When --dir is inside a git repository, the output also
// reports that repo's planning.autonomy verdict (the tracking-ref value as of
// the last fetch, not confirmed against the remote) and the
// combined authorization — the fleet flag alone never authorizes a planning
// pickup (#851/#877), so status makes the full grant chain visible.
//
// #1086: the combined verdict is now three-factor (attended + planRefined +
// repo autonomy), reading the fleet-wide planning.attended switch via the
// same strict QueryPlanningAttended reader `cenci planning attended status`
// uses, so the two commands can never disagree about whether a repo's
// pickups would actually fire. A malformed planning block therefore also
// exits 1 here (Q3) — a status surface must never render a broken config as
// a confident authorized state.
func runDispatchPlanRefined(args []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(os.Stderr, "cenci dispatch plan-refined: expected a subcommand: on, off, or status")
		os.Exit(2)
	}
	verb := args[0]

	fs := flag.NewFlagSet("plan-refined "+verb, flag.ExitOnError)
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	dir := fs.String("dir", ".", "repo directory for the autonomy verdict (default: current directory)")
	jsonOut := fs.Bool("json", false, "print result as JSON")
	_ = fs.Parse(args[1:])

	rejectExtra("cenci dispatch plan-refined", fs.Args())

	switch verb {
	case "on":
		if err := dispatch.SetPlanRefined(*configPath, true); err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: %v\n", err)
			os.Exit(1)
		}
	case "off":
		if err := dispatch.SetPlanRefined(*configPath, false); err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: %v\n", err)
			os.Exit(1)
		}
	case "status":
		// no mutation; just resolve and print below.
	default:
		fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: unknown subcommand %q\n", verb)
		os.Exit(2)
	}

	resolvedPath, err := dispatch.ResolveConfigPath(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: %v\n", err)
		os.Exit(1)
	}
	enabled, err := dispatch.QueryPlanRefined(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: %v\n", err)
		os.Exit(1)
	}
	attended, err := dispatch.QueryPlanningAttended(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: %v\n", err)
		os.Exit(1)
	}

	// Repo fields only render when --dir resolves to a git repo with an
	// origin remote — status must work from anywhere, so a plain directory
	// just gets the fleet flags. The autonomy probe reads the committed
	// config at refs/remotes/origin/<default> (the repository metadata
	// default_branch, #1475) as of the last fetch and fails closed
	// (unreadable) when the name or that ref doesn't resolve. Unlike the dispatch
	// gate, it never fetches and does not confirm the ref against the
	// remote default branch's current tip, so it can lag the gate.
	var repoName string
	var autonomy dispatch.RepoAutonomy
	if identity, derr := dispatch.DetectRepoIdentity(*dir); derr == nil {
		repoName = identity.Repo
		autonomy = dispatch.QueryRepoAutonomy(*dir, identity.Repo)
	}

	if *jsonOut {
		out := struct {
			Enabled      bool   `json:"enabled"`
			Config       string `json:"config"`
			Repo         string `json:"repo,omitempty"`
			RepoAutonomy string `json:"repo_autonomy,omitempty"`
			Authorized   *bool  `json:"authorized,omitempty"`
			Attended     bool   `json:"attended"`
		}{Enabled: enabled, Config: resolvedPath, Attended: attended}
		if repoName != "" {
			authorized := planningAttendedAuthorized(attended, enabled, autonomy)
			out.Repo = repoName
			out.RepoAutonomy = string(autonomy)
			out.Authorized = &authorized
		}
		data, err := json.Marshal(out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "cenci dispatch plan-refined: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(data))
		return
	}

	enabledStr := "disabled"
	if enabled {
		enabledStr = "enabled"
	}
	fmt.Printf("Planning pickup (dispatch.planRefined): %s (config: %s)\n", enabledStr, resolvedPath)
	if !enabled {
		fmt.Printf("  enable with: cenci dispatch plan-refined on\n")
	}
	if repoName != "" {
		fmt.Printf("  repo: %s\n", repoName)
		fmt.Printf("  repo autonomy (planning.autonomy @ origin/<default>, as of last fetch): %s\n", autonomy)
		fmt.Printf("  attended (planning.attended): %v\n", attended)
		if planningAttendedAuthorized(attended, enabled, autonomy) {
			fmt.Printf("  authorized: yes — Refined tickets here are picked up for unattended planning\n")
		} else {
			fmt.Printf("  authorized: no — needs attended off, the fleet flag on, and planning.autonomy \"lean\" committed on origin/<default>\n")
		}
	}
}

// renderDispatchState formats a watch.DispatchState as human-readable text
// for `dispatch loop on|off|status`. DaemonRunning gates whether the
// live-daemon fields (pass_running, last_run_at, last_dispatched,
// last_skipped, last_error) are shown. Since #220 the daemon always runs the
// embedded dispatch loop and publishes DaemonRunning=true via its broadcast
// snapshot, so this branch fires whenever a daemon is reachable; it only
// stays false when ResolveDispatchState falls back to config (no daemon
// running).
func renderDispatchState(state watch.DispatchState) string {
	var b strings.Builder

	enabledStr := "disabled"
	if state.Enabled {
		enabledStr = "enabled"
	}
	fmt.Fprintf(&b, "Dispatch loop: %s\n", enabledStr)

	daemonStr := "not running"
	if state.DaemonRunning {
		daemonStr = "running"
	}
	fmt.Fprintf(&b, "  daemon:   %s\n", daemonStr)

	if state.Interval != "" {
		fmt.Fprintf(&b, "  interval: %s\n", state.Interval)
	}

	if state.DaemonRunning {
		fmt.Fprintf(&b, "  pass_running: %v\n", state.PassRunning)
		if state.LastRunAt != "" {
			fmt.Fprintf(&b, "  last_run_at: %s\n", state.LastRunAt)
		}
		fmt.Fprintf(&b, "  last_dispatched: %d\n", state.LastDispatched)
		fmt.Fprintf(&b, "  last_skipped: %d\n", state.LastSkipped)
		if state.LastError != "" {
			fmt.Fprintf(&b, "  last_error: %s\n", state.LastError)
		}
	}

	// One line per repo whose configured tmux session the loop found missing on
	// enough consecutive passes (#1710), with the command that recovers it. The
	// session is %q-quoted like every other session name the loop prints.
	for _, stall := range state.Stalled {
		fmt.Fprintf(&b, "  stalled: %s session %q missing on %s; recover: %s\n", stall.Repo, stall.Session, stall.Socket, stall.Recover)
	}

	if state.ResolveError != "" {
		fmt.Fprintf(&b, "  resolve_error: %s\n", state.ResolveError)
	}

	return b.String()
}
