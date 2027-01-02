package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/daemon"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/localmode"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/readiness"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/up"
)

const autonomyUsage = `Usage: cenci autonomy setup [--mode off|pr-only|eligible-automerge] [--agent claude|codex] [--capacity N] [--yes] [--decline]
       Stage overrides: [--plan-agent claude|codex|inherit] [--implement-agent claude|codex|inherit]
       cenci autonomy agents [--refine CLIENT] [--plan CLIENT] [--implement CLIENT] [--babysit CLIENT] (CLIENT: claude|codex|inherit)
       cenci autonomy status [--json]
       cenci autonomy core
`

func runAutonomy(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, autonomyUsage)
		return 2
	}
	switch args[0] {
	case "--help", "-h":
		fmt.Print(autonomyUsage)
		return 0
	case "agents":
		if os.Getenv("CENCI_SANDBOX") == "1" {
			return hostOnly(os.Stderr, "cenci autonomy agents --help", "workflow defaults unchanged")
		}
		fs := flag.NewFlagSet("agents", flag.ContinueOnError)
		for _, name := range []string{"refine", "plan", "implement", "babysit"} {
			fs.String(name, "", "global client: claude, codex or inherit")
		}
		if err := fs.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
			return 0
		} else if err != nil || fs.NArg() != 0 || fs.NFlag() == 0 {
			fmt.Fprint(os.Stderr, autonomyUsage)
			return 2
		}
		changes := setupdefaults.WorkflowAgents{}
		fs.Visit(func(f *flag.Flag) { changes[f.Name] = f.Value.String() })
		if err := dispatch.SetWorkflowAgents(run.DefaultConfigPath(), changes); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Updated global workflow agents.")
		return 0
	case "status":
		return runAutonomyStatus(args[1:], os.Getenv("CENCI_SANDBOX") == "1")
	case "core":
		return runAutonomyCore(args[1:], os.Getenv("CENCI_SANDBOX") == "1")
	case "setup":
		path := run.DefaultConfigPath()
		tmuxConf := filepath.Join(filepath.Dir(path), upTmuxConfigName)
		host := setupHost{
			config: path, stdout: os.Stdout, stderr: os.Stderr, input: os.Stdin,
			terminal: stdinIsTerminal(), sandbox: os.Getenv("CENCI_SANDBOX") == "1",
			identity: autonomyIdentity, policy: readiness.ReadPolicy, report: autonomyReport,
			support: readiness.CheckRunnerSupport, activeRepos: babysit.ActiveLocalModeRepos,
			stageSupport: readiness.CheckStageRunnerSupport,
			tmuxConfig:   func() error { return up.CheckConfig(tmuxConf) },
			start: func(session string) error {
				opts := up.Opts{ConfigPath: tmuxConf, EnsureDaemon: ensureDetachedDaemon, LookPath: exec.LookPath, Env: os.Environ, Stderr: os.Stderr}
				return up.StartDetached(context.Background(), opts, session)
			}}
		return host.setup(args[1:])
	default:
		fmt.Fprint(os.Stderr, autonomyUsage)
		return 2
	}
}

func ensureDetachedDaemon() error {
	daemon.EnsureRunningWithEnv(up.ServerEnv(os.Environ()))
	if !daemon.Alive(ipc.DefaultEventSocketPath()) {
		return errors.New("daemon did not become reachable")
	}
	return nil
}

func autonomyIdentity() (dispatch.RepoIdentity, error) {
	dir, err := os.Getwd()
	if err != nil {
		return dispatch.RepoIdentity{}, err
	}
	return dispatch.SetupIdentity(dir)
}

type setupHost struct {
	config            string
	stdout, stderr    io.Writer
	input             io.Reader
	terminal, sandbox bool
	promptTimeout     time.Duration
	identity          func() (dispatch.RepoIdentity, error)
	policy            func(dispatch.RepoIdentity) readiness.Policy
	support           func(string) error
	stageSupport      func() error
	activeRepos       func() ([]string, error)
	start             func(string) error
	tmuxConfig        func() error
	report            func(string, dispatch.RepoIdentity) readiness.Report
}

// hostOnly is the sandbox refusal shared by setup and status: the container's
// config and tools are not the host's, so the commands are printed to run on
// the host and the caller exits 1.
func hostOnly(w io.Writer, commands, result string) int {
	_, _ = fmt.Fprintf(w, "On the host, from the repository checkout, run:\n%s\nresult: %s (run on the host)\n", commands, result)
	return 1
}

func (h setupHost) fail(code int, err error) int { _, _ = fmt.Fprintln(h.stderr, err); return code }

func (h setupHost) setup(args []string) (code int) {
	// Flush before each prompt or mutation so an unseen preview cannot be applied.
	output := bufio.NewWriter(h.stdout)
	h.stdout = output
	defer func() {
		if err := output.Flush(); err != nil {
			code = h.fail(1, err)
		}
	}()

	fs := flag.NewFlagSet("autonomy setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	opts := dispatch.SetupChoices{}
	fs.StringVar(&opts.Mode, "mode", "", "local mode")
	fs.StringVar(&opts.Agent, "agent", "", "client")
	fs.StringVar(&opts.PlanAgent, "plan-agent", "", "planning client override (inherit clears)")
	fs.StringVar(&opts.ImplementAgent, "implement-agent", "", "implementation client override (inherit clears)")
	fs.IntVar(&opts.Capacity, "capacity", -1, "repository concurrency cap")
	yes := fs.Bool("yes", false, "apply complete choices")
	fs.BoolVar(&opts.Decline, "decline", false, "record a local decline")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(h.stdout, autonomyUsage)
			return 0
		}
		return h.fail(2, err)
	}
	if fs.NArg() != 0 {
		return h.fail(2, errors.New("unexpected argument to autonomy setup"))
	}
	if opts.Decline && fs.NFlag() != 1 {
		return h.fail(2, errors.New("--decline must be used alone"))
	}
	provided := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	if provided["mode"] && !setupdefaults.ValidMode(opts.Mode) {
		return h.fail(2, errors.New("invalid --mode"))
	}
	if provided["agent"] && !setupdefaults.ValidAgent(opts.Agent) {
		return h.fail(2, errors.New("invalid --agent"))
	}
	for _, key := range []string{"plan-agent", "implement-agent"} {
		if value := fs.Lookup(key).Value.String(); provided[key] && !setupdefaults.ValidStageAgent(value) {
			return h.fail(2, fmt.Errorf("invalid --%s", key))
		}
	}
	stages := provided["plan-agent"] || provided["implement-agent"]
	opts.StagesOnly = stages && !provided["mode"] && !provided["agent"] && !provided["capacity"]
	if provided["capacity"] && opts.Capacity < 0 {
		return h.fail(2, errors.New("--capacity must be non-negative"))
	}
	if *yes && !opts.StagesOnly {
		required := []string{"mode", "capacity"}
		if !stages {
			required = append(required, "agent")
		}
		for _, key := range required {
			if !provided[key] {
				return h.fail(2, fmt.Errorf("--yes requires --%s", key))
			}
		}
	}
	if h.sandbox {
		// Copy only the final validated choices into the command.
		command := "cenci autonomy setup"
		for _, key := range []string{"mode", "agent", "plan-agent", "implement-agent", "capacity"} {
			if provided[key] {
				command += " --" + key + " " + fs.Lookup(key).Value.String()
			}
		}
		if opts.Decline {
			command += " --decline"
		}
		if *yes {
			command += " --yes"
		}
		return hostOnly(h.stdout, command+"\ncenci autonomy status", "not configured")
	}
	if !*yes && !opts.Decline && !h.terminal {
		return h.fail(2, errors.New("confirmation required: rerun with --yes"))
	}
	return h.configure(opts, *yes, output)
}

func (h setupHost) configure(opts dispatch.SetupChoices, yes bool, output *bufio.Writer) int {
	id, err := h.identity()
	if err != nil {
		return h.fail(1, err)
	}
	if h.config == "" {
		return h.fail(1, errors.New("config path unavailable"))
	}
	opts.Identity = id
	cfg, err := dispatch.LoadConfig(h.config)
	if err != nil {
		return h.fail(1, fmt.Errorf("config unreadable: %w", err))
	}
	var existing dispatch.RepoConfig
	for _, r := range cfg.Repos {
		if strings.EqualFold(r.Repo, id.Repo) {
			existing = r
			break
		}
	}
	if opts.Decline {
		p, err := dispatch.PreviewSetup(h.config, opts)
		if err != nil {
			return h.fail(1, err)
		}
		for _, change := range p.Changes {
			_, _ = fmt.Fprintln(h.stdout, change)
		}
		if err := output.Flush(); err != nil {
			return h.fail(1, err)
		}
		if err := p.Apply(); err != nil {
			return h.fail(1, err)
		}
		_, _ = fmt.Fprintln(h.stdout, "onboarding: declined")
		return 0
	}
	opts.Session = strings.TrimSpace(existing.Session)
	if opts.Session == "" {
		opts.Session = setupdefaults.DefaultSession
	}
	current := localmode.Parse(existing.Mode, existing.Agent)
	stageChoices := localmode.Parse(existing.Mode, existing.Agent, existing.PlanAgent, existing.ImplementAgent)
	agent := current.Agent
	if agent == "" {
		agent = setupdefaults.DefaultAgent
	}
	cap := cfg.ConcurrencyCap
	if existing.ConcurrencyCap != nil {
		cap = *existing.ConcurrencyCap
	}
	_, _ = fmt.Fprintf(h.stdout, "repo: %s\ncheckout: %s\nenrolled: %t\nlocal mode: %s\nagent: %s\ncapacity: %d\n", id.Repo, id.Dir, existing.Repo != "", current.Mode, agent, cap)
	if existing.Repo != "" {
		existingID, err := dispatch.SetupIdentity(existing.Dir)
		if err == nil && strings.EqualFold(existingID.Repo, id.Repo) {
			opts.Identity.Dir = existingID.Dir
			// Keep the operator's symlink spelling of a valid primary checkout.
			recorded, e1 := os.Stat(existing.Dir)
			primary, e2 := os.Stat(existingID.Dir)
			if e1 == nil && e2 == nil && os.SameFile(recorded, primary) {
				opts.Identity.Dir = existing.Dir
			}
		}
		_, _ = fmt.Fprintf(h.stdout, "mode: %s\n", h.report(h.config, id).Mode)
	} else {
		_, _ = fmt.Fprintln(h.stdout, "mode: not ready (repo not enrolled)")
	}
	reader := bufio.NewReader(h.input)
	if opts.StagesOnly {
		if existing.Repo == "" {
			return h.fail(2, errors.New("repo not enrolled; provide --mode and --capacity to enroll"))
		}
		// --yes confirms what is on screen, and nothing on screen says which mode
		// the stage change applies under when none is recorded.
		if recorded := localmode.Parse(existing.Mode, nil); yes && (recorded.Invalid != "" || !setupdefaults.ValidMode(recorded.Mode)) {
			return h.fail(2, errors.New("--yes requires --mode: no valid mode is recorded for this repo"))
		}
		return h.reviewSetup(opts, yes, true, reader, output)
	}
	if !yes {
		askStages := opts.Agent == ""
		if opts.Mode == "" {
			def := current.Mode
			if !setupdefaults.ValidMode(def) {
				def = setupdefaults.DefaultPromptMode
			}
			opts.Mode, err = h.ask(reader, "Mode (off / pr-only / eligible-automerge)", def)
			if err != nil {
				return h.fail(1, err)
			}
		}
		if opts.Agent == "" {
			opts.Agent, err = h.ask(reader, "Client (claude / codex)", agent)
			if err != nil {
				return h.fail(1, err)
			}
		}
		if askStages {
			for _, field := range []struct {
				dst            *string
				label, current string
			}{
				{&opts.PlanAgent, "Planning client", stageChoices.PlanAgent},
				{&opts.ImplementAgent, "Implementation client", stageChoices.ImplementAgent},
			} {
				if *field.dst != "" {
					continue
				}
				def := field.current
				if def == "" {
					def = setupdefaults.DefaultStageAgent
				}
				*field.dst, err = h.ask(reader, field.label+" (claude / codex / inherit)", def)
				if err != nil {
					return h.fail(1, err)
				}
				if !setupdefaults.ValidStageAgent(*field.dst) {
					return h.fail(2, fmt.Errorf("invalid %s", field.label))
				}
			}
		}
		if opts.Capacity < 0 {
			s, err := h.ask(reader, "Repo capacity", strconv.Itoa(cap))
			if err != nil {
				return h.fail(1, err)
			}
			opts.Capacity, err = strconv.Atoi(s)
			if err != nil {
				return h.fail(2, errors.New("invalid capacity"))
			}
		}
	}
	if !setupdefaults.ValidMode(opts.Mode) || (opts.Agent != "" && !setupdefaults.ValidAgent(opts.Agent)) || opts.Capacity < 0 {
		return h.fail(2, errors.New("invalid mode, client or capacity"))
	}
	return h.reviewSetup(opts, yes, existing.Repo != "", reader, output)
}

func (h setupHost) reviewSetup(opts dispatch.SetupChoices, yes, enrolled bool, reader *bufio.Reader, output *bufio.Writer) int {
	active := !opts.StagesOnly && opts.Mode != localmode.Off
	// An active mode starts the session on -L cenci with the tmux config. Refuse
	// before the preview and the apply prompt, so a plan that cannot complete is
	// never offered and no config is written for a session that cannot start.
	if active {
		if err := h.tmuxConfig(); err != nil {
			return h.fail(1, err)
		}
	}
	plan, notes, err := h.preview(opts)
	if err != nil {
		return h.fail(1, err)
	}
	_, _ = fmt.Fprintln(h.stdout, "Preview")
	for _, change := range plan.Changes {
		_, _ = fmt.Fprintln(h.stdout, change)
	}
	for _, note := range notes {
		_, _ = fmt.Fprintln(h.stdout, note)
	}
	if len(plan.Changes) == 0 {
		_, _ = fmt.Fprintln(h.stdout, "no changes")
	}
	if active {
		_, _ = fmt.Fprintf(h.stdout, "ensure: daemon and tmux session %q on -L cenci\n", opts.Session)
	}
	if !yes {
		answer, err := h.ask(reader, "Apply this setup? (y/N)", "n")
		if err != nil {
			return h.fail(1, err)
		}
		if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			_, _ = fmt.Fprintln(h.stdout, "result: declined")
			return 0
		}
	}
	// Recheck after interactive review and before widening any fleet switch.
	if !yes || plan.FleetChange {
		fresh, now, err := h.preview(opts)
		if err != nil {
			return h.fail(1, err)
		}
		if !slices.Equal(fresh.Changes, plan.Changes) || !slices.Equal(now, notes) {
			return h.fail(1, errors.New("setup preview changed; rerun setup"))
		}
	}
	if err := output.Flush(); err != nil {
		return h.fail(1, err)
	}
	return h.applySetup(opts, enrolled, plan)
}

func (h setupHost) applySetup(opts dispatch.SetupChoices, enrolled bool, plan *dispatch.SetupPlan) int {
	active := !opts.StagesOnly && opts.Mode != localmode.Off
	scope := opts.Identity.Repo
	if plan.FleetChange {
		scope = ""
	}
	if h.stageSupport != nil && (opts.PlanAgent != "" && opts.PlanAgent != setupdefaults.AgentInherit ||
		opts.ImplementAgent != "" && opts.ImplementAgent != setupdefaults.AgentInherit) {
		if err := h.stageSupport(); err != nil {
			return h.fail(1, err)
		}
	}
	if err := h.support(scope); err != nil {
		if opts.Mode == localmode.Off && enrolled {
			if revErr := plan.RevokeOnly(opts.Identity.Repo); revErr != nil {
				return h.fail(1, revErr)
			}
			_, _ = fmt.Fprintln(h.stdout, "local revocation recorded; the running automation cannot confirm enforcement")
		}
		return h.fail(1, err)
	}
	var offer *dispatch.SetupPlan
	var err error
	if active {
		plan, offer, err = plan.SplitOffer()
		if err != nil {
			return h.fail(1, err)
		}
	}
	unapplied := func(plan *dispatch.SetupPlan) {
		if plan != nil {
			for _, c := range plan.Changes {
				_, _ = fmt.Fprintln(h.stdout, "not applied:", c)
			}
		}
	}
	if err := plan.Apply(); err != nil {
		unapplied(plan)
		if active {
			_, _ = fmt.Fprintln(h.stdout, "not applied: start session and daemon")
		}
		unapplied(offer)
		return h.fail(1, err)
	}
	for _, c := range plan.Changes {
		_, _ = fmt.Fprintln(h.stdout, "applied:", c)
	}
	if active {
		if err := h.start(opts.Session); err != nil {
			_, _ = fmt.Fprintln(h.stdout, "not applied: start session and daemon")
			unapplied(offer)
			return h.fail(1, err)
		}
		_, _ = fmt.Fprintln(h.stdout, "applied: start session and daemon")
		// The startup probe may have raced a different daemon or an earlier
		// supervisor. Verify the process that actually became reachable.
		if err := h.support(scope); err != nil {
			unapplied(offer)
			return h.fail(1, err)
		}
	}
	if offer != nil {
		if err := offer.Apply(); err != nil {
			unapplied(offer)
			return h.fail(1, err)
		}
		for _, c := range offer.Changes {
			_, _ = fmt.Fprintln(h.stdout, "applied:", c)
		}
	}
	report := h.report(h.config, opts.Identity)
	_, _ = fmt.Fprintf(h.stdout, "mode: %s\n", report.Mode)
	return 0
}

func (h setupHost) ask(r *bufio.Reader, prompt, def string) (string, error) {
	_, _ = fmt.Fprintf(h.stdout, "%s [%s]: ", prompt, def)
	if output, ok := h.stdout.(*bufio.Writer); ok {
		if err := output.Flush(); err != nil {
			return "", err
		}
	}
	type reply struct {
		line string
		err  error
	}
	timeout := h.promptTimeout
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ch := make(chan reply, 1)
	go func() { s, err := r.ReadString('\n'); ch <- reply{s, err} }()
	select {
	case v := <-ch:
		// A final line without a newline arrives together with io.EOF.
		if v.err != nil && (v.line == "" || !errors.Is(v.err, io.EOF)) {
			return "", errors.New("input ended before confirmation")
		}
		s := strings.TrimSpace(v.line)
		if s == "" {
			s = def
		}
		return s, nil
	case <-timer.C:
		return "", errors.New("setup confirmation timed out")
	}
}
