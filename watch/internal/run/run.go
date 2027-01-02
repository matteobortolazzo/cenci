package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/daemon"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// ErrWindowSpawned is the sentinel a caller detects via errors.Is to
// distinguish a failure that happened AFTER ctrl.NewWindow already succeeded
// (#853) from any other Run failure. A tmux window was demonstrably created
// in that case -- an agent session is actually starting -- even though this
// call still returns an error, so dispatch's resume rollback can retain
// Working instead of restoring Input Needed (relying on the reconciler's
// interrupted-resume recovery as the backstop if that session turns out to
// be dead). `cenci run` exits 3 on it, which babysit counts as a dispatched
// ci-repair attempt (#1455). Every failure that occurs before ctrl.NewWindow
// ever succeeds must NOT wrap this sentinel.
var ErrWindowSpawned = errors.New("tmux window already spawned")

const (
	// StopQuestionsEnv is the variable a pane-mode dispatched session carries
	// beside the CENCI_ATTENDED=0 pin (#1630), and StopQuestionsPaneValue is its
	// only value. The sandbox launcher forwards it per exec under the same two
	// names. It is never a third attended value: pane mode is not a human, so
	// pipeline.Unattended() ignores it.
	StopQuestionsEnv       = "CENCI_STOP_QUESTIONS"
	StopQuestionsPaneValue = "pane"

	// RunRepoEnvName and GHRepoEnvName are the two variables a launch that was
	// given a repository (Opts.Repo) hands its worker, both holding that value:
	// cenci's own, and the one gh uses where a procedure names no repository
	// (#2124).
	RunRepoEnvName = herdr.RunRepoEnvName
	GHRepoEnvName  = herdr.GHRepoEnvName
)

// repoValuePattern is the shape of Opts.Repo. It accepts nothing the run record
// store would refuse, and every character it accepts is safe unquoted in a shell.
var repoValuePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,39}/[A-Za-z0-9_.-]{1,100}$`)

// ParseRepo reads a GitHub repository written <owner>/<name>. Neither part may be
// `.` or `..` or start with `-`, which gh would read as a flag. ok is false for
// any other value, the empty one included.
func ParseRepo(value string) (repo ticketstate.Repo, ok bool) {
	if !repoValuePattern.MatchString(value) {
		return ticketstate.Repo{}, false
	}
	owner, name, _ := strings.Cut(value, "/")
	for _, part := range []string{owner, name} {
		if part == "." || part == ".." || strings.HasPrefix(part, "-") {
			return ticketstate.Repo{}, false
		}
	}
	return ticketstate.Repo{Owner: owner, Name: name}, true
}

// errRepoValue refuses a malformed Opts.Repo. It never echoes the value.
var errRepoValue = errors.New("the repository must be a GitHub repository written <owner>/<name>")

// Controller is the small consumer-side tmux interface the launcher needs.
// *tmux.ExecClient satisfies it structurally (SetWindowOption already exists;
// CurrentSession/IsGroupedSession/NewWindow are added alongside it). Tests use
// their own mock. Every method takes the tmux socket it targets first; Run
// passes the one socket it resolved (Opts.TmuxSocket, else $TMUX's first field,
// else the cenci socket, #1431), never "". An empty socket stays the ambient
// server for other callers.
type Controller interface {
	CurrentSession(socket string) (string, error)
	// Launch-target methods receive tmux's exact-match session form.
	IsGroupedSession(socket, session string) (bool, error)
	NewWindow(socket, session, name, shellCommand string) error
	// NewWindowIDs is NewWindow that also returns the window and pane ids tmux
	// assigned (#1659). Only a `cenci run` Remote Control launch calls it, to
	// record where its run lives; dispatch and babysit never do.
	NewWindowIDs(socket, session, name, shellCommand string) (windowID, paneID string, err error)
	SetWindowOption(socket, target, key, value string) error
	// HasSession reports whether session exists on the tmux server (#927):
	// the dispatch spawn path's per-repo pre-mutation gate uses this to
	// classify a configured-but-absent session before ever claiming a
	// ticket Working. It is never consulted by Run itself (:163-176 stays
	// as-is for the interactive `cenci run` path).
	HasSession(socket, session string) (bool, error)
}

// Opts holds the resolved launcher inputs, mirroring the `run` flags.
type Opts struct {
	Workflow string
	// Backend: empty or tmux uses the tmux controller; herdr uses Herdr Core. The empty
	// value stays tmux for dispatch and babysit; only the `cenci run` flag defaults to
	// herdr (#1800).
	Backend string
	// RequireTrackedRepo binds a worker request to a tracked Herdr launch
	// with the built-in sandbox argv in this GitHub owner/repository.
	// Empty preserves ordinary launch behavior.
	RequireTrackedRepo string
	// Ticket is the full skill argument: a ticket id or task description plus
	// any additional context (e.g. "42 focus on the API layer"). It is
	// substituted whole into {ticket}; only its first token drives the
	// numeric window-name prefix (babysit's ci-repair argument leads with the
	// PR number for that reason, #1455).
	Ticket  string
	Agent   string // --agent; empty uses workflowAgents then the default agent
	Sandbox bool   // resolved --sandbox value; only honored when SandboxSet
	// SandboxSet is whether --sandbox/--no-sandbox was passed (flag > config).
	SandboxSet bool
	Model      string // --model
	Session    string // --session; empty uses the current tmux session
	// TmuxSocket is the tmux server socket every launch call targets (#1431);
	// empty resolves one with tmux.ResolveSocket.
	TmuxSocket string
	// Repo is `--repo`: the GitHub repository (<owner>/<name>, see ParseRepo) the
	// run belongs to. When set, no launch step reads the checkout's origin remote,
	// not even to compare: the run record, the session and terminal names and the
	// board label use this value, and the worker receives it as CENCI_RUN_REPO and
	// GH_REPO (#2124). Empty keeps the origin lookups. babysit sets it; a
	// malformed value refuses the launch.
	Repo       string
	Slug       string // --slug
	ConfigPath string // --config
	DryRun     bool   // --dry-run
	// WindowTicket, when non-empty, is the ticket identity used to derive the
	// tmux window join key (`<number>-<skill>`), overriding Ticket for naming
	// only. dispatch sets this to the numeric issue number while passing the
	// plan file path as Ticket (the implement skill's positional argument);
	// without it the plan path — non-numeric — slugs into a name that neither
	// Lazyboards nor dispatch's own `<number>-implement` matching can join on.
	WindowTicket string
	// Dir, when set, is the working directory the window starts in: a
	// `cd <dir> &&` prefix is prepended to the built command so a dispatched
	// session lands in its repo (finding that repo's .plans/ and git tree).
	Dir string

	// Unattended pins CENCI_ATTENDED=0 into the spawned window's environment
	// (#1087). Two callers set it: dispatch sets it on every session it
	// launches, and babysit sets it on every session it launches through
	// `cenci run --unattended` (#1497). #1086's fleet gate already stops
	// dispatch from starting a planning session while planning.attended is on,
	// so this is defense-in-depth for a flag toggled mid-flight — a dispatched
	// session must never route into an interactive AskUserQuestion inside a
	// detached tmux window, where it would wait forever with the ticket stuck
	// on Working. Left false by an interactive `cenci run` WITHOUT
	// `--unattended`, which leaves the variable entirely unset: absent is
	// its own meaningful third state ("no launcher resolved this; read the host
	// config") for the skill-side resolution order. The one exception is an
	// attended Remote Control implement launch (#1704), which pins
	// CENCI_ATTENDED=1 itself and is never Unattended.
	Unattended bool

	// RemoteControl (#1645, #1704) asks the Claude refine or implement sandbox
	// launch to name its session through Claude's native interactive
	// `--remote-control=<name>` flag, so the Claude app lists it: `<owner>/<repo>
	// #<ticket>` for refine, `<owner>/<repo> #<ticket> implement` for implement.
	// Only `cenci run` sets it; dispatch and babysit never do. Run refuses an
	// unsupported combination with ErrRemoteControlUnsupported and, without Repo, a
	// missing GitHub origin with a plain error, both before anything is spawned. A
	// Remote Control implement launch also pins CENCI_ATTENDED=1 (tmux prefix,
	// Herdr pin `1`), so the session asks its planning questions and stops for plan
	// review.
	RemoteControl bool

	// UseConfigRemoteControl (#1703, #1704) lets the host run config's
	// remoteControl.refine or remoteControl.implement key (each read only by its own
	// workflow) request Remote Control for a run that has neither RemoteControl nor
	// NoRemoteControl. Only `cenci run` sets it; dispatch and babysit never do, so a
	// key in the config never reaches them. Unlike RemoteControl the request is
	// soft: a launch that cannot honor it runs without Remote Control after one
	// `remote-control: off:` line on Warn, and nothing is refused. It also makes a
	// refine or implement dry run say where its request came from, including `off`.
	UseConfigRemoteControl bool
	// NoRemoteControl (#1703) is `--no-remote-control`: the run requests no Remote
	// Control whatever the config says. Setting it together with RemoteControl is
	// refused.
	NoRemoteControl bool
	// RequireRemoteControl (#1703) is `--json`, which reports a tracked run's
	// result. On Herdr Core (#1743) every tracked launch has one, Remote Control or
	// not; an untracked launch has none. On tmux only a Remote Control run is
	// tracked, so a launch that requested none or whose config request is ineligible
	// has none. Run then returns
	// ErrRemoteControlRequired before anything is spawned or reserved (on tmux
	// instead of the soft off line). The name predates #1743.
	RequireRemoteControl bool

	// Refine holds the collaborators of a tracked launch's reservation flow (#1659);
	// see RefineSeams. Read by a Remote Control launch and, on Herdr Core, by every
	// launch of a trackable workflow (#1800); never by a tmux launch that requests no
	// Remote Control.
	Refine RefineSeams

	// Reservation is `--reservation`: the holder ID of the capacity ledger entry the
	// caller reserved for this launch. That one entry then does not count as another
	// worker, and the run takes its launch ID. Only a tracked Herdr launch accepts
	// it, and it reaches no child process, record or output.
	Reservation string

	// DeclineLegacy, when set, turns on the legacy check (#1802) and reads babysit's
	// supervisors for it. A tracked Herdr launch is then refused, as an unknown
	// result with a recovery line, while a tmux worker, tmux run record or armed
	// tmux supervisor may still hold the ticket, and a tmux launch on a host with no
	// tmux is an error. A dry run is never checked. Only `cenci run` sets it;
	// dispatch, babysit and fleet never do.
	DeclineLegacy LegacySupervisorReader

	// StopQuestionsPane (#1630) adds CENCI_STOP_QUESTIONS=pane next to the
	// CENCI_ATTENDED=0 pin, so a dispatched Claude session of a repo that opted
	// in with dispatch.repos[].stopQuestions: "pane" learns it should ask its
	// stop question in its own pane. It is honored only together with
	// Unattended: a launch without the pin carries neither variable, so pane
	// mode can never exist without CENCI_ATTENDED=0 and never counts as a human.
	// dispatch decides who sets it (Claude launches of pane repos only). On Herdr
	// Core (#2053) the launcher script also clears an inherited value, and an
	// unattended pane launch sets it through `env` on the agent argv.
	StopQuestionsPane bool

	// RequireExecutable refuses a missing host executable before launching a
	// configured split-stage worker. When sandboxed this is the sandbox launcher,
	// which remains responsible for provisioning the client inside the container.
	RequireExecutable bool

	// HerdrSpace (#1778) reads the Herdr app space of the calling terminal for a
	// Herdr launch: it is given $HC_TERMINAL_ID (already checked as a terminal
	// address) and returns that terminal's `herdr.space` label and whether it has a
	// usable one. nil uses the real, bounded `herdr-core get` lookup
	// (herdr.SpaceOf). Never called without $HC_TERMINAL_ID or on the tmux backend;
	// a dry run calls it too, since it prints the argv the launch would use.
	HerdrSpace func(address string) (space string, ok bool)

	// Out receives dry-run output; nil defaults to os.Stdout.
	Out io.Writer

	// Warn receives the warning printed when the launch directory cannot be
	// recorded on the new window (#1250) and the "requested" note of a
	// Remote Control launch once its window or terminal exists (#1645); nil
	// defaults to os.Stderr.
	Warn io.Writer

	// EnsureDaemon starts the cenci daemon if it isn't already running,
	// and waits briefly for it to come up; nil uses the real implementation
	// (daemon.EnsureRunning). Called right before the window is
	// spawned (never on dry-run or a refused grouped session): the sandbox
	// launcher (`cenci open`) only mounts the event socket into the sandbox
	// if it already exists at container launch (#139), so a window spawned
	// before the daemon is up never gets status wired in for its whole
	// lifetime.
	EnsureDaemon func()

	// ProbeAdapter verifies, for a host (sandbox off) Codex launch of a built-in
	// workflow, that the installed cenci@cenci Codex plugin is enabled and
	// carries the workflow's declared adapter (#1237). command is the first
	// token of the resolved host command; adapter is the flow-plugin path from
	// BuiltinAdapter. It returns an ErrAdapterUnavailable-wrapping error to
	// refuse. nil uses the installed plugin and adapter. Never called on
	// dry-run, sandbox, Claude or user-defined launches.
	ProbeAdapter func(command, workflow, adapter string) error
}

// Run resolves the (agent, workflow) command and starts it in a new terminal.
// The Herdr backend creates an independent terminal through Herdr Core.
// The default tmux backend names the window <number>-<skill> and turns automatic-rename off so
// the daemon later preserves the join key instead of overwriting it with a
// detected task name. It then records the absolute launch directory as the
// frontend.RepoDirOption window option (#1250); failing to do so prints a
// warning to Opts.Warn and still returns nil. With DryRun it prints the
// resolution and spawns nothing. Before anything is spawned it refuses, without
// wrapping ErrWindowSpawned, a disabled agent (ErrAgentDisabled), a missing
// template (ErrMissingTemplate), an unsatisfied sandbox request
// (ErrSandboxUnavailable), a host Codex launch whose installed plugin lacks
// the workflow's adapter (ErrAdapterUnavailable) and an unsupported
// --remote-control combination (ErrRemoteControlUnsupported). A request taken from
// the config (Opts.UseConfigRemoteControl) is never refused: a launch that cannot
// honor it prints one `remote-control: off:` line to Opts.Warn and runs without
// Remote Control, unless Opts.RequireRemoteControl on tmux turns that into
// ErrRemoteControlRequired. With Opts.RequireRemoteControl an untracked Herdr Core
// launch is ErrRemoteControlRequired. An Opts.Reservation that is malformed, or on
// any launch but a tracked Herdr one, is ErrReservationUnsupported.
func Run(opts Opts, ctrl Controller) error {
	var result RemoteResult
	return run(opts, ctrl, &result)
}

// RunResult is Run that also returns what a tracked launch found or did (#1659).
// Only a real (not dry-run) Remote Control run on either backend, or a real Herdr
// Core launch of a trackable workflow (#1800: one of the five refinerun workflows, a
// positive-integer first word of the ticket, a repository from Opts.Repo or a GitHub
// origin, and a host launch or a
// sandbox launch with the built-in sandboxCommand), reserves, looks up or reuses a
// run, and only it fills the result; every other call returns the zero
// RemoteResult, whose state is StateUnknown. err is a launch failure: a result
// with state unknown is a successful read of an unprovable state, not an error,
// and it does not mean nothing is running: a launch whose confirm the store refused
// (the reservation was no longer held) reports unknown although its terminal
// exists, with no address, no window id and a recovery line naming that terminal.
// `cenci run --json` prints this result (#1743: for every tracked Herdr launch,
// and for a Remote Control run on tmux).
//
// A tracked run first reads the dispatch ledger and the refine-run record
// of (repository, issue). When a worker or a run already holds the issue, or its
// state cannot be proven, nothing is spawned and the state is returned with a nil
// error. With Opts.DeclineLegacy, legacy tmux work on the issue is such a state
// too (unknown, with its own recovery line). Otherwise it reserves the run,
// spawns, and confirms where it lives: a failure before the window or terminal
// exists releases the reservation; every later failure keeps it
// (ErrWindowSpawned, or tmux.ErrWindowMayExist and timeouts) so the next call
// classifies the run instead of launching a second.
func RunResult(opts Opts, ctrl Controller) (RemoteResult, error) {
	var result RemoteResult
	err := run(opts, ctrl, &result)
	return result, err
}

// lookLauncher resolves command as the terminal will: a relative path is read
// from the launch directory, because the terminal runs it after its cd.
func lookLauncher(command, dir string) (string, error) {
	lookup := command
	if strings.ContainsRune(lookup, filepath.Separator) && !filepath.IsAbs(lookup) {
		abs, err := filepath.Abs(filepath.Join(strings.TrimSpace(dir), lookup))
		if err != nil {
			return "", err
		}
		lookup = abs
	}
	path, err := exec.LookPath(lookup)
	if err != nil {
		return "", fmt.Errorf("launcher %q unavailable: %w", command, err)
	}
	return path, nil
}

func run(opts Opts, ctrl Controller, result *RemoteResult) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	cfg, err := Load(opts.ConfigPath)
	if err != nil {
		return err
	}

	// 1. Resolve agent: flag > workflow > host default > built-in default.
	agent := strings.TrimSpace(opts.Agent)
	if agent == "" {
		agent = cfg.WorkflowAgents[opts.Workflow]
	}
	if agent == "" {
		agent = cfg.DefaultAgent
	}
	if agent == "" {
		agent = setupdefaults.DefaultAgent
	}
	// A disabled agent is refused before sandbox resolution or session lookup.
	// BuildCommand repeats the check so it protects its other callers too.
	if err := checkAgentEnabled(agent); err != nil {
		return err
	}
	named, repoNamed := ParseRepo(opts.Repo)
	if opts.Repo != "" && !repoNamed {
		return errRepoValue
	}

	// Resolve sandbox: explicit flag wins, else config default, else sandbox
	// (the container is the mandatory runtime — #98). --no-sandbox opts out.
	// sandboxSource records which of the three asked for it, so a sandbox
	// request the agent cannot satisfy can say where the request came from.
	sandbox, sandboxSource := opts.Sandbox, "with --sandbox"
	switch {
	case opts.SandboxSet:
	case cfg.Sandbox != nil:
		sandbox, sandboxSource = *cfg.Sandbox, `by "sandbox": true in `+cfg.configRef()
	default:
		sandbox, sandboxSource = setupdefaults.LaunchInSandbox(nil), "by the sandbox-on default (#98)"
	}

	// The Remote Control request (#1645, #1703) is resolved, refused or declined,
	// and its session named, before BuildCommand output is used: nothing below
	// LookPath, tmux, Herdr or the daemon runs for a launch that cannot succeed.
	request, err := resolveRemoteControl(opts, cfg, agent, sandbox)
	if err != nil {
		return err
	}
	// A named repository stands where a read origin would, so the board labels
	// never read origin either.
	if repoNamed {
		request.identity.Repo, request.originRead, request.github = named, true, true
	}
	remote, remoteName := request.identity, request.identity.Name

	// 2 + 5. Resolve template and build the launcher command. Every refusal
	// here (disabled agent, missing template, unsatisfied sandbox) precedes
	// session resolution, so nothing is spawned and none wraps ErrWindowSpawned.
	argv, err := cfg.BuildCommand(agent, opts.Workflow, opts.Ticket, opts.Model, sandbox)
	if errors.Is(err, ErrSandboxUnavailable) {
		return fmt.Errorf("%w (sandbox requested %s)", err, sandboxSource)
	}
	if err != nil {
		return err
	}
	if remoteName != "" {
		if argv, err = insertRemoteControl(argv, remoteName); err != nil {
			return err
		}
	}
	if opts.RequireTrackedRepo != "" {
		// A terminal and launch ID cannot prove which prompt or container
		// an override selected. Check the effective command before LookPath
		// replaces its first word, keeping the worker's model selection.
		model := opts.Model
		if model == "" {
			model = cfg.Agents[agent].Model
		}
		want, err := builtinConfig().BuildCommand(agent, opts.Workflow, opts.Ticket, model, true)
		if !sandbox || err != nil || !slices.Equal(argv, want) {
			return errors.New("a tracked fleet launch requires the built-in sandbox workflow")
		}
	}
	// agentAt is the argv element that names the host agent: the first, or the one
	// after the formatter's `--` on a wrapped host Codex launch (#2101), which
	// then names two executables, the formatter and Codex.
	agentAt := 0
	if !sandbox && agent == setupdefaults.AgentCodex && cfg.Agents[agent].Workflows[opts.Workflow].streamHost {
		agentAt = slices.Index(argv, "--") + 1
	}
	if !opts.DryRun && (opts.RequireExecutable || opts.Backend == "herdr") {
		// Compact leaves one index when the first element is the agent itself.
		for _, i := range slices.Compact([]int{0, agentAt}) {
			path, err := lookLauncher(argv[i], opts.Dir)
			if err != nil {
				return err
			}
			if opts.Backend == "herdr" {
				// The long-running Core has its own PATH. Launch the same executable
				// the caller selected and that the host adapter probe inspects.
				argv[i], err = filepath.Abs(path)
				if err != nil {
					return err
				}
			}
		}
	}

	// A host Codex launch of a built-in workflow needs the installed cenci@cenci
	// plugin to carry that workflow's adapter, or the window would start a
	// session that cannot run the skill (#1237). Refuse before session
	// resolution, daemon start and window creation; the refusal never wraps
	// ErrWindowSpawned. Dry-run never probes, sandbox launches rely on boot-time
	// provisioning, and user-defined workflows declare no adapter.
	var hostProfile string
	if !sandbox && agent == setupdefaults.AgentCodex && (!opts.DryRun || opts.Backend == "herdr") {
		if adapter, ok := BuiltinAdapter(agent, opts.Workflow); ok {
			argv[agentAt], hostProfile, err = opts.hostCodexProfile(argv[agentAt], adapter, opts.directCodexTicket(cfg))
			if err != nil {
				return err
			}
		}
	}

	// WindowTicket can supply a numeric ticket for naming while the workflow
	// itself receives a plan path.
	nameArg := opts.Ticket
	if wt := strings.TrimSpace(opts.WindowTicket); wt != "" {
		nameArg = wt
	}
	name := windowName(nameArg, opts.Workflow, opts.Slug)
	if name == "" {
		name = slugify(opts.Workflow)
	}
	// A real Remote Control launch on tmux names its window the way the record
	// store looks it up (<issue>-<workflow>), whatever spelling of the number the
	// ticket argument used (042). The dry run keeps the #1645 spelling. A tracked
	// Herdr launch, Remote Control or not, is named by its run's repo-scoped
	// terminal name in the dry run too, so the dry run names the effective target
	// (#1800).
	var reserving *remoteIdentity
	if opts.Backend == "herdr" {
		tracked, ok, err := request.herdrTracked(opts, cfg, agent, sandbox, nameArg)
		if err != nil {
			return err
		}
		if ok {
			request.tracked = tracked
			name = tracked.key().TerminalName()
		}
		// --json on Herdr Core follows this tracking decision (#1743): it reports any
		// tracked launch, and is refused here, before the off line and before anything
		// is reserved or spawned, for every other one.
		if opts.RequireRemoteControl && !ok {
			return herdrRequiredError(opts.Workflow)
		}
	} else if remoteName != "" && !opts.DryRun {
		reserving = &remote
		name = runName(remote.Issue, remote.Workflow)
	}
	if opts.RequireTrackedRepo != "" && (request.tracked.Issue == 0 || !strings.EqualFold(request.tracked.key().Repo, opts.RequireTrackedRepo)) {
		return errors.New("a tracked Herdr launch in the requested GitHub repository is required")
	}
	// Only a tracked Herdr launch reads the caller's reservation; anywhere else it
	// would start a worker the ledger entry does not describe.
	if opts.Reservation != "" && (!capacity.ValidHolderID(opts.Reservation) || !request.tracking()) {
		return ErrReservationUnsupported
	}
	// A config request this launch cannot honor says so once, here, before either
	// backend branch, and the run goes on without Remote Control (#1703).
	if request.offReason != "" {
		_, _ = fmt.Fprintln(opts.warnWriter(), remoteControlOffLine(request.offReason))
	}
	// The legacy check runs before the backend switch, so it precedes every
	// herdr-core and tmux call (#1802).
	if opts.DeclineLegacy != nil && !opts.DryRun {
		switch {
		case opts.Backend == "herdr" && request.tracking():
			if res, refused := declineLegacy(opts, request.tracked, name); refused {
				*result = res
				return nil
			}
		case opts.Backend == "" || opts.Backend == "tmux":
			if err := checkTmuxInstalled(); err != nil {
				return err
			}
		}
	}
	ensure := opts.EnsureDaemon
	if ensure == nil {
		ensure = daemon.EnsureRunning
	}
	switch opts.Backend {
	case "herdr":
		return launchHerdr(opts, name, argv, hostProfile, cfg.TemplateProvenance(agent, opts.Workflow), request, nameArg, agent, out, ensure, result)
	case "", "tmux":
	default:
		return fmt.Errorf("unknown terminal backend %q", opts.Backend)
	}
	source := request.dryRunSource(opts)
	shellCommand := shellJoin(argv)
	if hostProfile != "" {
		shellCommand = "CODEX_HOME=" + shellQuote(hostProfile) + " " + shellCommand
	}

	// Pin the attended flag off for an unattended (dispatch or babysit) spawn, as a
	// shell env assignment scoped to the agent command alone (#1087). It rides
	// in the command string for the same reason Dir does — no Controller
	// change is needed — and covers both runtimes: a sandboxed session's
	// launcher honors this pinned value over the host planning.attended flag,
	// and a --no-sandbox session's skill reads the variable directly. Applied
	// BEFORE the Dir prefix below so the assignment lands on the agent argv
	// rather than on the `cd` that precedes it. A pane-mode launch (#1630) adds
	// its marker inside this same block, directly after the unchanged pin, so a
	// pane launch can never lack CENCI_ATTENDED=0 and pane mode never changes
	// what counts as unattended.
	//
	// The other pin (#1704) is CENCI_ATTENDED=1, on a Remote Control implement
	// launch only: the phone and the terminal share one attended conversation, so
	// planning asks its questions in the session and stops for plan review whatever
	// the host's planning.attended says. It sits on the agent argv the same way,
	// after the cd and, on a real launch, after the launch-ID assignment. A refine
	// launch and an implement launch without Remote Control stay unpinned, and
	// Unattended never reaches this branch with a Remote Control request.
	//
	// A named repository's two assignments go on first, so the attended pin stays
	// ahead of them, directly after the cd. ParseRepo's characters need no quoting.
	if repoNamed {
		shellCommand = RunRepoEnvName + "=" + opts.Repo + " " + GHRepoEnvName + "=" + opts.Repo + " " + shellCommand
	}
	if opts.Unattended {
		prefix := "CENCI_ATTENDED=0 "
		if opts.StopQuestionsPane {
			prefix += StopQuestionsEnv + "=" + StopQuestionsPaneValue + " "
		}
		// Sandbox launchers derive the origin from the pin. A host worker
		// would otherwise inherit tmux's origin and could count as attended.
		if !sandbox {
			prefix += "CENCI_ATTENDED_ORIGIN=pinned "
		}
		shellCommand = prefix + shellCommand
	} else if remoteName != "" && opts.Workflow == refinerun.WorkflowImplement {
		shellCommand = "CENCI_ATTENDED=1 " + shellCommand
	}

	// When a start directory is requested, cd into it first so the session
	// lands in its repo. The directory rides in the command string, so no
	// Controller change is needed.
	agentCommand, cdPrefix := shellCommand, ""
	if dir := strings.TrimSpace(opts.Dir); dir != "" {
		cdPrefix = "cd " + shellQuote(dir) + " && "
	}
	shellCommand = cdPrefix + agentCommand

	// Resolve the one tmux socket every Controller call below targets (#1431):
	// the explicit --tmux-socket value, else the invoking pane's server, else
	// the cenci socket. A malformed value is refused here, before any tmux
	// call and without wrapping ErrWindowSpawned, so it can never fall back to
	// the ambient server.
	socket, err := resolveSocket(opts.TmuxSocket)
	if err != nil {
		return err
	}

	// 3. Resolve target session: flag > current tmux session.
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		s, serr := ctrl.CurrentSession(socket)
		s = strings.TrimSpace(s)
		switch {
		case serr == nil && s != "":
			session = s
		case opts.DryRun:
			session = "(current tmux session)"
		default:
			return fmt.Errorf("not inside a tmux session; pass --session <name> or run from within tmux")
		}
	}

	// 7. Dry-run: print the resolution and stop before touching tmux state.
	if opts.DryRun {
		text := fmt.Sprintf("session: %s\nwindow:  %s\ncommand: %s\ntemplate: %s\n",
			session, name, shellCommand, cfg.TemplateProvenance(agent, opts.Workflow))
		if remoteName != "" {
			text += remoteControlLine(remoteName) + "\n"
		}
		if source != "" {
			text += remoteControlSourceLine(source) + "\n"
		}
		_, err := io.WriteString(out, text)
		return err
	}

	// Every scripted launch operation must use the same exact session target.
	// The earlier HasSession probe alone cannot close the race where that
	// session disappears and a same-prefixed sibling remains before launch.
	// Keep session itself raw for human-facing errors and dry-run output. Always
	// add the marker here because a raw tmux session name may itself begin with
	// an equals sign.
	exactSession := "=" + session

	// 4. Safety guard: refuse grouped sessions — a new window would propagate
	// to every session in the group.
	grouped, err := ctrl.IsGroupedSession(socket, exactSession)
	if err != nil {
		return fmt.Errorf("checking session %q: %w", session, err)
	}
	if grouped {
		return fmt.Errorf("refusing to spawn into grouped session %q: new windows propagate to all sessions in the group; target an ungrouped session with --session", session)
	}

	// A Remote Control launch reserves its run before anything is spawned. When a
	// worker or a run already holds the issue, or its state cannot be proven, that
	// is the result and nothing launches. The launch ID rides in the command after
	// the cd prefix, like CENCI_ATTENDED, so it reaches the agent command.
	var rr *remoteRun
	if reserving != nil {
		if rr, err = newRemoteRun(opts, remote, refinerun.BackendTmux, socket, session, name); err != nil {
			return err
		}
		res, launch, err := rr.admit()
		if err != nil {
			return err
		}
		if !launch {
			*result = res
			return nil
		}
		shellCommand = cdPrefix + rr.commandPrefix() + agentCommand
	}

	ensure()

	var placement refinerun.Placement
	if rr != nil {
		placement.WindowID, placement.PaneID, err = ctrl.NewWindowIDs(socket, exactSession, name, shellCommand)
		if err != nil {
			return rr.afterTmuxSpawnError(fmt.Errorf("creating window %q in session %q: %w", name, session, err))
		}
	} else if err := ctrl.NewWindow(socket, exactSession, name, shellCommand); err != nil {
		return fmt.Errorf("creating window %q in session %q: %w", name, session, err)
	}
	// The request has been made once the window exists, even if a later step
	// fails: say so, and only that (cenci cannot observe a mobile connection).
	if remoteName != "" {
		_, _ = fmt.Fprintln(opts.warnWriter(), remoteControlLine(remoteName))
	}
	// Record where the run lives before any other post-spawn step, so a failure of
	// one of them still leaves a record the next call can classify. A confirm the
	// store refused as stale (the reservation was no longer held) does not stop
	// the steps below: the window exists, so they still run, but the result becomes
	// unknown instead of launched.
	confirmRefused := false
	if rr != nil {
		if confirmRefused, err = rr.confirm(placement); err != nil {
			return fmt.Errorf("window %q was created but %w: %w", name, err, ErrWindowSpawned)
		}
	}
	// Pin the name so the daemon flags the window ManuallyNamed and preserves
	// the join key instead of renaming it to the detected task.
	target := exactSession + ":=" + name
	if err := ctrl.SetWindowOption(socket, target, "automatic-rename", "off"); err != nil {
		displayTarget := session + ":" + name
		note := ""
		if confirmRefused {
			note = "; " + rr.untrackedNote()
		}
		return fmt.Errorf("setting automatic-rename off on %q: %w: %w%s", displayTarget, err, ErrWindowSpawned, note)
	}

	// Record the launch directory so the window-cleanup pass can resolve this
	// window's repository later (#1250). The window is already running, so a
	// failure here only costs it the auto-close: warn and report success. This
	// failure must never wrap ErrWindowSpawned, which dispatch reads as a failed
	// launch.
	if err := recordRepoDir(ctrl, socket, target, opts.Dir); err != nil {
		_, _ = fmt.Fprintf(opts.warnWriter(), "warning: could not record the launch directory on window %s: %v; window will not be auto-closed\n",
			session+":"+name, err)
	}
	switch {
	case confirmRefused:
		*result = rr.notOwned()
	case rr != nil:
		*result = rr.launched(placement)
	}
	return nil
}

// warnWriter is where Run's stderr-bound text goes: Opts.Warn, else os.Stderr.
func (o Opts) warnWriter() io.Writer {
	if o.Warn == nil {
		return os.Stderr
	}
	return o.Warn
}

// errRemoteControlOrigin is the fixed message for a launch whose session cannot
// be named. It never wraps ticketstate's error: that keeps a remote URL's scheme,
// host and path, and this feature prints no URL (#1645). Only ticketstate's
// FailureDetail may follow the text (withOriginDetail).
var errRemoteControlOrigin = errors.New("--remote-control needs the repository's GitHub origin remote (owner/repo) to name the session")

// withOriginDetail appends ticketstate.FailureDetail to a fixed origin error,
// which stays matchable with errors.Is. With no detail it returns fixed as is.
func withOriginDetail(fixed error, detail string) error {
	if detail == "" {
		return fixed
	}
	return fmt.Errorf("%w: %s", fixed, detail)
}

// remoteControlOriginTimeout bounds the two git calls that resolve the origin.
const remoteControlOriginTimeout = 10 * time.Second

// remoteRefusal is why a launch cannot request Remote Control: an unsupported
// combination (detail names the part, the ticket text is never echoed) or, without
// Opts.Repo, a repository whose GitHub origin cannot be read (origin). The zero value is no
// refusal. One check serves both requests: --remote-control turns a refusal into
// an error, remoteControl.refine or remoteControl.implement turns it into a
// `remote-control: off:` line.
type remoteRefusal struct {
	detail string
	origin bool
	// originDetail is why the origin could not be read, for err only.
	originDetail string
}

func (r remoteRefusal) refused() bool { return r.origin || r.detail != "" }

// err is the strict refusal of --remote-control: ErrRemoteControlUnsupported with
// the detail, or errRemoteControlOrigin with originDetail.
func (r remoteRefusal) err() error {
	if r.origin {
		return withOriginDetail(errRemoteControlOrigin, r.originDetail)
	}
	return fmt.Errorf("%w %s", ErrRemoteControlUnsupported, r.detail)
}

// reason is the soft refusal's text, the part of the off line after `off: `. It is
// fixed and URL-free.
func (r remoteRefusal) reason() string {
	if r.origin {
		return "no GitHub origin remote (owner/repo) to name the session"
	}
	return "not supported " + r.detail
}

// remoteRequest is how a launch's Remote Control request resolved. identity is
// the run to reserve, set only when Remote Control is on, with RequestedBy naming
// who asked. offReason is why a config request was declined; the run goes on
// without Remote Control.
type remoteRequest struct {
	identity  remoteIdentity
	offReason string

	// tracked is the run a Herdr launch reserves (#1800): the Remote Control identity,
	// or an ordinary launch's own with no session name. The zero value reserves nothing.
	tracked remoteIdentity

	// A Herdr launch can reuse the same local git read for board labels,
	// including a failed read that declined a soft request. Opts.Repo counts as read.
	originRead bool
	github     bool
}

// tracking reports whether the launch reserves a run.
func (r remoteRequest) tracking() bool { return r.tracked.Issue > 0 }

// remoteSourceOff is the dry-run source of a refine or implement run that requests
// no Remote Control; the other two sources are RequestedByFlag and
// RequestedByConfig.
const remoteSourceOff = "off"

// remoteControlWorkflow reports whether wf may request Remote Control: refine and
// implement (#1704), the closed set the run-record store keys.
func remoteControlWorkflow(wf string) bool {
	return wf == refinerun.WorkflowRefine || wf == refinerun.WorkflowImplement
}

// remoteControlKey is the host config key that requests Remote Control for wf, as
// the user writes it in messages: remoteControl.implement for implement and
// remoteControl.refine for every other workflow, so the text of every launch that
// is not an implement run stays as it was.
func remoteControlKey(wf string) string {
	if wf == refinerun.WorkflowImplement {
		return "remoteControl.implement"
	}
	return "remoteControl.refine"
}

// resolveRemoteControl settles who, if anyone, requests Remote Control for this
// launch (#1703, #1704). Precedence: --remote-control (strict: every refusal is an
// error, before anything is spawned), then --no-remote-control (off), then, for a
// `cenci run` refine or implement launch, that workflow's key in the host config
// (remoteControl.refine or remoteControl.implement; soft: a refusal is offReason,
// not an error). With RequireRemoteControl a tmux launch that ends with no Remote
// Control run is ErrRemoteControlRequired instead; a Herdr Core launch is judged
// after its tracking decision (#1743), in run.
func resolveRemoteControl(opts Opts, cfg FileConfig, agent string, sandbox bool) (remoteRequest, error) {
	var req remoteRequest
	switch {
	case opts.RemoteControl && opts.NoRemoteControl:
		return req, errors.New("--remote-control conflicts with --no-remote-control")
	case opts.RemoteControl:
		id, refusal := req.checkRemoteControl(opts, cfg, agent, sandbox)
		if refusal.refused() {
			return req, refusal.err()
		}
		id.RequestedBy = RequestedByFlag
		req.identity = id
	case opts.NoRemoteControl:
	case opts.UseConfigRemoteControl && cfg.RemoteControl.requested(opts.Workflow):
		id, refusal := req.checkRemoteControl(opts, cfg, agent, sandbox)
		if refusal.refused() {
			req.offReason = refusal.reason()
			break
		}
		id.RequestedBy = RequestedByConfig
		req.identity = id
	}
	if opts.RequireRemoteControl && req.identity.Name == "" && opts.Backend != "herdr" {
		return req, req.requiredError(opts, cfg)
	}
	return req, nil
}

// ErrReservationUnsupported refuses a reservation this launch cannot use. The text
// is fixed and never echoes the holder ID.
var ErrReservationUnsupported = errors.New("--reservation needs a capacity holder ID and a tracked Herdr Core launch")

// herdrRequiredError is ErrRemoteControlRequired for a Herdr Core launch `--json`
// cannot report (#1743): a workflow the run store does not key, or an untracked
// launch. The text is fixed and echoes no argument.
func herdrRequiredError(workflow string) error {
	if !trackedWorkflow(workflow) {
		return fmt.Errorf("%w: --json reports refine, implement, ci-repair, merge-repair and babysit-review runs only", ErrRemoteControlRequired)
	}
	return fmt.Errorf("%w: this Herdr Core launch is untracked (tracking needs a ticket whose first word is a positive integer, "+
		"--repo or a GitHub origin remote, and the host or the built-in sandboxCommand)", ErrRemoteControlRequired)
}

// requiredError is ErrRemoteControlRequired on tmux, with what the caller can do
// about it.
func (r remoteRequest) requiredError(opts Opts, cfg FileConfig) error {
	key := remoteControlKey(opts.Workflow)
	switch {
	case r.offReason != "":
		return fmt.Errorf("%w: %s is true but is off for this launch: %s", ErrRemoteControlRequired, key, r.offReason)
	case opts.NoRemoteControl:
		return fmt.Errorf("%w: --no-remote-control turns it off", ErrRemoteControlRequired)
	}
	return fmt.Errorf("%w: pass --remote-control, or set %s to true in %s", ErrRemoteControlRequired, key, cfg.configRef())
}

// dryRunSource is the value of a dry run's `remote-control source:` line: who
// requested Remote Control, `off` for a `cenci run` refine or implement launch that
// did not, and "" (no line) for every other launch, including dispatch's and
// babysit's.
func (r remoteRequest) dryRunSource(opts Opts) string {
	switch {
	case r.identity.RequestedBy != "":
		return r.identity.RequestedBy
	case remoteControlWorkflow(opts.Workflow) && (opts.UseConfigRemoteControl || opts.NoRemoteControl):
		return remoteSourceOff
	}
	return ""
}

// checkRemoteControl checks that the launch is a supported Remote Control
// combination and returns the issue it works on: the session name
// `<owner>/<repo> #<ticket>` (plus ` implement` for an implement launch, #1704),
// the GitHub repository (Opts.Repo, else the resolved origin), the issue number,
// the launch directory and the workflow (#1659). An unsupported combination or,
// without Opts.Repo, a repository whose GitHub origin cannot be read is a
// refusal. Nothing has been spawned either way.
func (r *remoteRequest) checkRemoteControl(opts Opts, cfg FileConfig, agent string, sandbox bool) (remoteIdentity, remoteRefusal) {
	unsupported := func(detail string) (remoteIdentity, remoteRefusal) {
		return remoteIdentity{}, remoteRefusal{detail: detail}
	}
	number, numbered := leadingTicketNumber(opts.Ticket)
	switch pin := os.Getenv("CENCI_ATTENDED"); {
	case opts.Unattended:
		return unsupported("with --unattended")
	case !sandbox && opts.SandboxSet:
		return unsupported("without the sandbox (--no-sandbox)")
	case !sandbox:
		return unsupported(`without the sandbox ("sandbox": false in ` + cfg.configRef() + ")")
	case agent != setupdefaults.AgentClaude:
		return unsupported(fmt.Sprintf("with agent %q (Claude only)", agent))
	case !remoteControlWorkflow(opts.Workflow):
		return unsupported(fmt.Sprintf("with workflow %q (refine and implement only)", opts.Workflow))
	case !numbered:
		return unsupported("without a ticket whose first word is a positive integer")
	case !cfg.builtinClaudeWorkflow(opts.Workflow):
		return unsupported("with a config file that overrides agents.claude.workflows." + opts.Workflow + " or agents.claude.sandboxCommand")
	case pin != "" && pin != "1":
		// launchHerdr forwards such a value as an unattended pin; the opt-in is an
		// attended interview. An empty value counts as unset, as it does there.
		return unsupported("with an inherited CENCI_ATTENDED other than 1")
	}

	noOrigin := remoteRefusal{origin: true}
	dir, err := launchRepoDir(opts.Dir)
	if err != nil {
		return remoteIdentity{}, noOrigin
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteControlOriginTimeout)
	defer cancel()
	var id ticketstate.Identity
	repo, named := ParseRepo(opts.Repo)
	switch {
	case named:
		// The caller named the repository: origin is never read (#2124).
		id.Repo = repo
	case opts.Backend == "herdr":
		id, r.github, err = ticketstate.ResolveLaunch(ctx, dir)
		r.originRead = true
	default:
		id, err = (&ticketstate.Resolver{}).Resolve(ctx, dir)
	}
	if err != nil {
		noOrigin.originDetail = ticketstate.FailureDetail(err)
		return remoteIdentity{}, noOrigin
	}
	issue, err := strconv.Atoi(number)
	if err != nil {
		// Digits too many for an int: not a ticket number the record store can key.
		return unsupported("without a ticket whose first word is a positive integer")
	}
	return remoteIdentity{
		Name:     remoteSessionName(id.Repo, issue, opts.Workflow),
		Repo:     id.Repo,
		Issue:    issue,
		Dir:      dir,
		Workflow: opts.Workflow,
		Agent:    agent,
	}, remoteRefusal{}
}

// remoteSessionName is the Claude app session name of a Remote Control run:
// `<owner>/<repo> #<number>`, followed by ` implement` for an implement run.
func remoteSessionName(repo ticketstate.Repo, issue int, workflow string) string {
	name := repo.Owner + "/" + repo.Name + " #" + strconv.Itoa(issue)
	if workflow == refinerun.WorkflowImplement {
		// The refine session keeps the plain name, so the two runs of one ticket never
		// share a session name in the Claude app.
		name += " " + refinerun.WorkflowImplement
	}
	return name
}

// errTrackingOrigin is the fixed message of a launch that would be tracked by its
// repository but whose origin remote git could not be read. It never wraps
// ticketstate's error, which can name a path or a remote URL. Only ticketstate's
// FailureDetail may follow the text (withOriginDetail).
var errTrackingOrigin = errors.New("the repository's origin remote could not be read, so this run cannot be tracked; try again")

// trackedWorkflow reports whether wf is one of the workflows the run store keys.
func trackedWorkflow(wf string) bool {
	switch wf {
	case refinerun.WorkflowRefine, refinerun.WorkflowImplement, refinerun.WorkflowCIRepair,
		refinerun.WorkflowMergeRepair, refinerun.WorkflowBabysitReview:
		return true
	}
	return false
}

// herdrTracked resolves the run a Herdr Core launch reserves before it spawns
// (#1800). A Remote Control launch reserves its own identity. Any other launch is
// tracked when its workflow is one the run store keys, the first word of ticket is a
// positive integer, it has a repository (Opts.Repo, else a GitHub origin), and it
// runs on the host or in a sandbox
// whose command is the built-in one (the container of a custom command is not the
// one the placement resolver names). Everything else keeps today's unreserved
// launch, and so does a repository whose lack of a GitHub origin git confirmed. An
// origin whose absence is not confirmed (git did not answer, a git location override
// is set, several origin URLs) fails the launch, a dry run included, because
// guessing "untracked" there could launch a duplicate of a run that is live.
// The origin read is recorded for the board labels, so it happens once. With
// Opts.Repo there is none.
func (r *remoteRequest) herdrTracked(opts Opts, cfg FileConfig, agent string, sandbox bool, ticket string) (remoteIdentity, bool, error) {
	if r.identity.Name != "" {
		return r.identity, true, nil
	}
	number, numbered := leadingTicketNumber(ticket)
	issue, convErr := strconv.Atoi(number)
	if !numbered || convErr != nil || !trackedWorkflow(opts.Workflow) || (sandbox && !cfg.builtinSandboxCommand(agent)) {
		return remoteIdentity{}, false, nil
	}
	dir, err := launchRepoDir(opts.Dir)
	if err != nil {
		return remoteIdentity{}, false, fmt.Errorf("resolving Herdr working directory: %w", err)
	}
	repo, named := ParseRepo(opts.Repo)
	if !named {
		ctx, cancel := context.WithTimeout(context.Background(), remoteControlOriginTimeout)
		defer cancel()
		id, github, err := ticketstate.ResolveLaunch(ctx, dir)
		r.originRead, r.github = true, err == nil && github
		switch {
		case errors.Is(err, ticketstate.ErrOriginUnreadable):
			return remoteIdentity{}, false, withOriginDetail(errTrackingOrigin, ticketstate.FailureDetail(err))
		case err != nil || !github:
			return remoteIdentity{}, false, nil
		}
		repo = id.Repo
	}
	return remoteIdentity{Repo: repo, Issue: issue, Dir: dir, Workflow: opts.Workflow, Agent: agent, Host: !sandbox}, true, nil
}

// leadingTicketNumber returns the first word of ticket, as written, when it is a
// positive integer: ASCII digits only, at least one of them non-zero. The window
// name uses the same word, so the session and the window stay aligned.
func leadingTicketNumber(ticket string) (string, bool) {
	fields := strings.Fields(ticket)
	if len(fields) == 0 || !isNumeric(fields[0]) || strings.Trim(fields[0], "0") == "" {
		return "", false
	}
	return fields[0], true
}

// remoteControlLine is the one honest statement of a Remote Control launch,
// printed in the dry-run output and on stderr after the spawn: cenci can only
// say the connection was requested, never that a phone connected.
func remoteControlLine(name string) string {
	return fmt.Sprintf("remote-control: requested as %q (not a confirmed mobile connection)", name)
}

// remoteControlOffLine is the one stderr line of a config request that was
// declined: the run goes on without Remote Control, and the line says why.
func remoteControlOffLine(reason string) string {
	return "remote-control: off: " + reason
}

// remoteControlSourceLine is the dry run's extra line naming where the request
// came from (flag, config or off). It is a line of its own so remoteControlLine
// stays byte-identical.
func remoteControlSourceLine(source string) string {
	return "remote-control source: " + source
}

// recordRepoDir writes the absolute launch directory onto the window as
// frontend.RepoDirOption.
func recordRepoDir(ctrl Controller, socket, target, dir string) error {
	repoDir, err := launchRepoDir(dir)
	if err != nil {
		return err
	}
	return ctrl.SetWindowOption(socket, target, frontend.RepoDirOption, repoDir)
}

// resolveSocket returns the tmux socket a launch targets: an explicit socket
// when one is given (it must pass the shape check), else tmux.ResolveSocket (the
// first field of $TMUX, else the cenci socket). The result is never "", which
// every socket-carrying call reads as "bare tmux on the ambient server".
func resolveSocket(explicit string) (string, error) {
	if explicit == "" {
		return tmux.ResolveSocket()
	}
	if !tmux.ValidSocket(explicit) {
		return "", fmt.Errorf("%w: %q", tmux.ErrMalformedSocket, explicit)
	}
	return explicit, nil
}

// launchRepoDir returns the absolute directory the new window starts in: the
// trimmed Dir made absolute against the caller's cwd, else the cwd itself.
// `tmux new-window` without -c starts in the calling client's cwd, so os.Getwd
// matches where an unset Dir window really lands.
func launchRepoDir(dir string) (string, error) {
	if dir = strings.TrimSpace(dir); dir != "" {
		return filepath.Abs(dir)
	}
	return os.Getwd()
}

// shellJoin quotes each arg and joins them into a single POSIX shell command
// line suitable for tmux new-window (which runs it via the shell).
func shellJoin(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

// shellQuote single-quotes s when it contains anything outside a conservative
// safe set, escaping embedded single quotes. Safe words pass through unquoted.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if !isShellSafe(r) {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return s
}

// isShellSafe reports whether r may appear unquoted in a POSIX shell word.
func isShellSafe(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	default:
		return strings.ContainsRune("-_./:=@%+", r)
	}
}
