package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox/launcher"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// refinePlacement resolves the sandbox container and container runtime a refine or
// implement Remote Control run (#1704) of the repository at dir will live in: the
// container `cenci open` names for that checkout and the runtime a flag-free
// `cenci open` would use there. It is injected into internal/run, which cannot
// import the launcher (an import cycle), and runs before anything is reserved.
func refinePlacement(agent, dir string) (container, runtime string, err error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("resolving the home directory: %w", err)
	}
	scope := launcher.ComputeScope(agent, "", dir, home)
	if scope.RepoRoot == "" {
		return "", "", errors.New("the launch directory is not inside a git repository")
	}
	runtime, err = launcher.DefaultRepoRuntime(scope.RepoRoot)
	if err != nil {
		return "", "", err
	}
	return scope.ContainerName, runtime, nil
}

// legacySupervisor is the legacy check's reader of babysit state (#1802).
// internal/run takes it as a seam and reads no supervisor state itself. For a
// repair PR with no babysit state it asks GitHub what the PR closes (#2060).
func legacySupervisor(repo string, number int, byPR bool, repairPRs ...int) (run.LegacySupervisor, error) {
	claim, err := babysit.ArmedTmuxSupervisorWithGitHub("", repo, number, byPR, repairPRs...)
	return run.LegacySupervisor(claim), err
}

func runRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	backend := fs.String("backend", "herdr", "terminal backend: herdr (the default, a direct Herdr Core terminal) or tmux (the legacy option, retired by #1748; --session or --tmux-socket without --backend selects it)")
	agent := fs.String("agent", "", "agent to launch (claude, codex, ...); default from config or claude")
	sandbox := fs.Bool("sandbox", false, "launch inside the sandbox container (the default)")
	noSandbox := fs.Bool("no-sandbox", false, "force a host launch (overrides the sandbox default)")
	model := fs.String("model", "", "model override passed to the agent")
	session := fs.String("session", "", "target tmux session (default: current session); without --backend it selects the tmux backend")
	dir := fs.String("dir", "", "working directory for the workflow (default: current)")
	repo := fs.String("repo", "", "the GitHub repository (<owner>/<name>) this run belongs to, used instead of the checkout's origin remote, which is then never read (cenci babysit sets it)")
	slug := fs.String("slug", "", "tmux window name or Herdr label for free-text runs (numeric tickets use <number>-<skill>)")
	configPath := fs.String("config", "", "path to config.json (default: $XDG_CONFIG_HOME/cenci/config.json)")
	dryRun := fs.Bool("dry-run", false, "print the resolved target and command without spawning")
	unattended := fs.Bool("unattended", false, "pin CENCI_ATTENDED=0 on the launched agent command (cenci babysit sets it)")
	remoteControl := fs.Bool("remote-control", false, "refine and implement only: name the sandboxed Claude session <owner>/<repo> #<number> (<owner>/<repo> #<number> implement for implement, which also pins CENCI_ATTENDED=1) so the Claude app can list it (Claude, sandbox, attended, built-in template); refused when the launch cannot honor it")
	noRemoteControl := fs.Bool("no-remote-control", false, `refine and implement only: do not request Remote Control, even when "remoteControl": {"refine": true} (for refine) or "remoteControl": {"implement": true} (for implement) is set in the run config`)
	tmuxSocket := fs.String("tmux-socket", "", "tmux server socket to launch on (absolute path; default: the invoking pane's server, else the cenci socket); without --backend it selects the tmux backend")
	jsonOut := fs.Bool("json", false, `for a tracked run (a numbered refine, implement, ci-repair, merge-repair or babysit-review Herdr Core launch in a GitHub repository on the host or the built-in sandbox, Remote Control or not; on tmux only refine and implement with Remote Control requested by --remote-control or by "remoteControl": {"refine": true} / "remoteControl": {"implement": true}): print one JSON result object (state, previous, runner, terminal, reopen, recovery, requestedBy, verdict, ...) on stdout; exit 1 when the state is unknown`)
	reservation := fs.String("reservation", "", "tracked Herdr Core launches only (cenci sets it): holder ID of the capacity reservation made for this launch, the one ledger entry that does not block it")

	// The stdlib flag parser stops at the first positional, but the documented
	// form is `run <workflow> [ticket] [flags]`. Peel leading positionals, parse
	// the rest as flags, then fold in any trailing positionals.
	var positionals []string
	i := 0
	for i < len(args) && !strings.HasPrefix(args[i], "-") {
		positionals = append(positionals, args[i])
		i++
	}
	_ = fs.Parse(args[i:])
	positionals = append(positionals, fs.Args()...)

	if len(positionals) < 1 {
		fmt.Fprintln(os.Stderr, "cenci run: usage: cenci run <workflow> [ticket] [flags]")
		os.Exit(2)
	}
	// Conflicting inputs are errors (docs/cli-conventions.md): never pick one.
	if *remoteControl && *noRemoteControl {
		fmt.Fprintln(os.Stderr, "cenci run: --remote-control conflicts with --no-remote-control")
		os.Exit(2)
	}
	// --json reports a reservation's state, which only a real tracked run has, so a
	// dry run has none (#1659). Whether the launch is tracked is for run.Run to settle
	// (Opts.RequireRemoteControl below): on Herdr Core its tracking decision (#1743),
	// on tmux a Remote Control request, which the config may be the one making.
	if *jsonOut && *dryRun {
		fmt.Fprintln(os.Stderr, "cenci run: --json cannot be combined with --dry-run: a dry run has no run state to report")
		os.Exit(2)
	}
	var backendSet, reservationSet, repoSet bool
	var tmuxFlag string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "repo":
			repoSet = true
		case "reservation":
			reservationSet = true
		case "backend":
			backendSet = true
		case "session", "tmux-socket":
			tmuxFlag = f.Name
		}
	})
	// Herdr Core is the default whatever the caller's terminal is. An explicit
	// tmux-only flag still selects tmux, because babysit re-runs `cenci run
	// --session` without --backend until #1682 moves it; --backend herdr with one
	// of them is refused below.
	if !backendSet && tmuxFlag != "" {
		*backend = "tmux"
	}
	switch *backend {
	case "tmux":
	case "herdr":
		if tmuxFlag != "" {
			fmt.Fprintf(os.Stderr, "cenci run: --%s conflicts with --backend herdr\n", tmuxFlag)
			os.Exit(2)
		}
	default:
		fmt.Fprintln(os.Stderr, "cenci run: --backend must be tmux or herdr")
		os.Exit(2)
	}

	// An explicit empty or malformed repository is refused rather than ignored: an
	// ignored one would read the checkout's origin. The value is never echoed.
	if _, ok := run.ParseRepo(*repo); repoSet && !ok {
		fmt.Fprintln(os.Stderr, "cenci run: --repo needs a GitHub repository written <owner>/<name>")
		os.Exit(2)
	}

	// An explicit empty or malformed holder ID is refused rather than ignored: an
	// ignored one would launch with no reservation. The value is never echoed.
	if reservationSet && (!capacity.ValidHolderID(*reservation) || *backend == "tmux") {
		fmt.Fprintln(os.Stderr, "cenci run: --reservation needs a capacity holder ID and the Herdr Core backend")
		os.Exit(2)
	}

	// A usage error, before any tmux call. The rejected value is never echoed:
	// it may hold a tab or newline that would break the one-line hint.
	if *tmuxSocket != "" {
		if !tmux.ValidSocket(*tmuxSocket) {
			fmt.Fprintln(os.Stderr, "cenci run: --tmux-socket must be an absolute path with no tab or newline")
			os.Exit(2)
		}
		// Without --session the target is $TMUX_PANE's session, a %N that only
		// means something on the invoking pane's own server (#1431).
		paneSocket, _, _ := strings.Cut(os.Getenv("TMUX"), ",")
		if strings.TrimSpace(*session) == "" && *tmuxSocket != paneSocket {
			fmt.Fprintln(os.Stderr, "cenci run: --tmux-socket is not this pane's tmux server; pass --session <name> to launch on it")
			os.Exit(2)
		}
	}

	opts := run.Opts{
		Backend:    *backend,
		Workflow:   positionals[0],
		Agent:      *agent,
		Model:      *model,
		Session:    *session,
		TmuxSocket: *tmuxSocket,
		Dir:        *dir,
		Repo:       *repo,
		Slug:       *slug,
		ConfigPath: *configPath,
		DryRun:     *dryRun,
		Unattended: *unattended,

		Reservation: *reservation,

		RemoteControl: *remoteControl,
		// `cenci run` is the only caller that lets the host config request Remote
		// Control (#1703); dispatch and babysit leave all three unset.
		UseConfigRemoteControl: true,
		NoRemoteControl:        *noRemoteControl,
		RequireRemoteControl:   *jsonOut,
	}
	// Everything after the workflow is the skill argument: a ticket id or task
	// description plus optional context (mirrors `/cenci:<workflow> $ARGUMENTS`).
	// Join so unquoted multi-word context survives shell splitting.
	if len(positionals) >= 2 {
		opts.Ticket = strings.Join(positionals[1:], " ")
	}
	if *sandbox || *noSandbox {
		opts.SandboxSet = true
		opts.Sandbox = *sandbox && !*noSandbox
	}
	// The placement resolver is always there: a Remote Control request, from the flag
	// or the config, and every trackable Herdr launch (#1800) resolve the sandbox
	// container the agent will live in before anything is reserved.
	opts.Refine.Placement = refinePlacement
	// `cenci run` alone declines legacy tmux work (#1802); dispatch, babysit and
	// fleet keep their own launch paths.
	opts.DeclineLegacy = legacySupervisor
	if *jsonOut {
		// The JSON object is the only thing on stdout: the Herdr address line the
		// launched output prints would be a second value.
		opts.Out = io.Discard
	}

	res, err := run.RunResult(opts, &tmux.ExecClient{})
	// A result is reported for a run that requested Remote Control: the flag always
	// (a zero result then fails closed as unknown), the config only when it did
	// (RequestedBy is empty for a run that went on without it, #1703); and for any
	// other launch that was tracked (#1800), which an untracked one never is.
	if err == nil && !opts.DryRun && (opts.RemoteControl || res.Tracked) {
		reportRemote(res, *jsonOut)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cenci run: %v\n", err)
		// Exit 2: a --remote-control combination that is not supported is a usage
		// conflict, refused before anything was spawned (#1645). So is --json with
		// no tracked run to report (#1703, #1743), and --reservation on any launch
		// but a tracked Herdr one.
		if errors.Is(err, run.ErrRemoteControlUnsupported) || errors.Is(err, run.ErrRemoteControlRequired) ||
			errors.Is(err, run.ErrReservationUnsupported) {
			os.Exit(2)
		}
		// Exit 3: the window was spawned but its post-spawn setup failed
		// (#1455). A self-exec caller (babysit) cannot see the Go sentinel, so
		// the status is its only signal that an agent session is starting.
		if errors.Is(err, run.ErrWindowSpawned) {
			os.Exit(3)
		}
		os.Exit(1)
	}
}

// reportRemote prints a real tracked run's result (Remote Control, or since #1800 any
// reserved Herdr launch) and exits 1 when its state is unknown (#1659). With --json
// the one object goes to stdout and nothing else does. Without it a launched run
// prints exactly what it always did (the stderr note and the Herdr address, both from
// run.Run), an active or starting one prints `<state>: <session name>` (the terminal
// name for a run with no session) and its reopen line on stdout, and an unknown one
// prints its reason and its recovery line on stderr. Every state but unknown exits 0.
func reportRemote(res run.RemoteResult, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(res); err != nil {
			fmt.Fprintf(os.Stderr, "cenci run: writing the result: %v\n", err)
			os.Exit(1)
		}
	} else {
		switch res.State {
		case run.StateActive, run.StateStarting:
			// One checked write: a failed write (a full disk) is exit 1 with a
			// fixed stderr line, never a silent exit 0. The error is not echoed,
			// because a write error names the stdout path.
			// An ordinary tracked run has no session name; its terminal's is the handle.
			name := res.SessionName
			if name == "" {
				name = res.Terminal.Name
			}
			text := fmt.Sprintf("%s: %s\n", res.State, name)
			if res.Reopen != nil {
				text += fmt.Sprintf("reopen: %s\n", *res.Reopen)
			}
			if _, err := io.WriteString(os.Stdout, text); err != nil {
				fmt.Fprintln(os.Stderr, "cenci run: cannot write the result to stdout")
				os.Exit(1)
			}
		case run.StateUnknown:
			fmt.Fprintf(os.Stderr, "cenci run: unknown: %s\n", res.Reason)
			if res.Recovery != nil {
				fmt.Fprintf(os.Stderr, "recovery: %s\n", *res.Recovery)
			}
		}
	}
	if res.State == run.StateUnknown {
		os.Exit(1)
	}
}
