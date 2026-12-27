package streamfmt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

const (
	// DefaultResultGrace is how long the agent may keep running after its
	// result (or after its output ended) before it is sent SIGTERM.
	DefaultResultGrace = 3 * time.Second
	// DefaultWaitDelay bounds how long the formatter waits for the agent's
	// output to drain once the agent has exited: a grandchild that keeps the
	// pipe open must not keep the window open.
	DefaultWaitDelay = 2 * time.Second
	// DefaultReportHold is how old the last status report is when Run returns:
	// Core clears the status in the same moment the program exits, so the outcome
	// has to stay readable for a while first.
	DefaultReportHold = 500 * time.Millisecond

	// statusReport is Herdr Core's status report (OSC 7501): a state and the
	// client name, never any output text.
	statusReport = "\x1b]7501;state=%s:app=%s\x07"
	stateWorking = "working"
	stateDone    = "done"
	stateError   = "error"

	// postKillWait is how long, on top of WaitDelay, the formatter waits for an
	// agent to disappear after SIGKILL before giving up on it.
	postKillWait = 5 * time.Second
	// sttyTimeout bounds one real stty call.
	sttyTimeout = 5 * time.Second
)

// The agent names Options.Agent takes.
const (
	AgentClaude = "claude"
	AgentCodex  = "codex"
)

// dialect is what differs between the clients: how a stream line reads and the
// client name a status report carries.
type dialect struct {
	render lineRenderer
	app    string
}

// dialectOf returns the dialect of agent; an empty name means Claude.
func dialectOf(agent string) (dialect, bool) {
	switch agent {
	case "", AgentClaude:
		return dialect{render: render, app: "claude-code"}, true
	case AgentCodex:
		return dialect{render: renderCodex, app: "codex"}, true
	}
	return dialect{}, false
}

// Options configures one Run. Every seam has a production default, so only
// Argv, Stdout and Stderr are required; tests replace the rest.
type Options struct {
	// Argv is the agent command and its arguments: Argv[0] is resolved through
	// PATH. It must not be empty.
	Argv []string
	// Agent names the client whose stream Argv prints: AgentClaude or
	// AgentCodex. It picks the line renderer and the client name in the status
	// reports. Empty means AgentClaude.
	Agent string
	// Sandbox turns on the in-container stop: before the host client is
	// signaled, this worker's launch is killed through KillLaunch. Inside tmux
	// the launch is the one recorded on this pane's tags; otherwise it is the
	// run record of $CENCI_RUN_LAUNCH_ID, read through LookupLaunch. Without it
	// neither is ever read.
	Sandbox bool
	// Stdout receives the rendered stream and every "[cenci]" note. Stderr is
	// handed to the agent as its stderr, unrendered.
	Stdout, Stderr io.Writer

	// Report turns on the Herdr Core status reports (OSC 7501) on Stdout. The
	// caller sets it only when Stdout is a Core terminal.
	Report bool
	// ReportHold is how old the last report must be before Run returns; zero
	// means DefaultReportHold.
	ReportHold time.Duration

	// ResultGrace is the time the agent may keep running after its first result
	// (or after its output ended) before SIGTERM; zero means DefaultResultGrace.
	ResultGrace time.Duration
	// KillGrace is the time between SIGTERM and SIGKILL, and the TERM to KILL
	// window handed to KillLaunch (production: sandbox.GraceFromEnv()); zero
	// means no wait.
	KillGrace time.Duration
	// WaitDelay bounds the agent's exec wait and the drain of its output after
	// it exits; zero means DefaultWaitDelay.
	WaitDelay time.Duration

	// Signals delivers the termination signals the caller subscribed to
	// (SIGINT, SIGTERM, SIGHUP in production); nil never fires.
	Signals <-chan os.Signal
	// Terminal reports that the formatter's stdin is a terminal: its echo is
	// then disabled for the run and restored afterwards. Without it no stty
	// runs.
	Terminal bool

	// Getenv reads $TMUX, $TMUX_PANE and $CENCI_RUN_LAUNCH_ID for the sandbox
	// stop; nil is os.Getenv.
	Getenv func(string) string
	// ListPanes reads the panes of the window holding target on the tmux server
	// at socket; nil is tmux.ListWindowPaneProcs.
	ListPanes func(socket, target string) ([]tmux.PaneProc, error)
	// LookupLaunch resolves the runtime and container of a verified run record's
	// launch ID, for the sandbox stop outside tmux. Its error must name no
	// launch ID or path. With nil nothing is stopped outside tmux.
	LookupLaunch func(ctx context.Context, launchID string) (rt, container string, err error)
	// KillLaunch stops the in-container agent of one launch; nil is
	// sandbox.KillLaunch.
	KillLaunch func(ctx context.Context, rt, container, id string, grace time.Duration, stdout, stderr io.Writer) error
	// Stty runs stty on the formatter's own terminal and returns its trimmed
	// output; nil runs the real binary.
	Stty func(args ...string) (string, error)
}

// Run executes the agent in opts.Argv, renders its event stream (the one
// opts.Agent prints) to opts.Stdout and stops it once it has finished, so the
// window it runs in can close. A result is Claude's `result` event or Codex's
// `turn.completed` or `turn.failed`. It returns the process exit code:
//
//   - 0: the run reported a result that was not an error;
//   - 1: the last result was an error, no result arrived (the stream ended, or
//     a signal came first) or the agent could not start;
//   - 2: Argv is empty or Agent is unknown.
//
// The agent starts with stdin on /dev/null, in the formatter's own process
// group (so the host close path, which kills the pane's group, still reaches
// it) and with Stderr passed straight through. After the first result (or after
// the output ends without one) the agent has ResultGrace to exit on its own;
// otherwise the formatter stops it: under Sandbox the recorded launch is killed
// first, then the host process gets SIGTERM and, after KillGrace, SIGKILL. A
// signal on opts.Signals or a cancelled ctx stops it at once the same way.
// Failures of the formatter's own helpers (the pane read, LookupLaunch,
// KillLaunch, stty) are one "[cenci]" line each and never block the exit.
//
// Under Report the run's state is written to Stdout as it changes: working once
// the agent has started, then done or error at each result, and error when the
// run ends without one or the agent cannot start. A failed report write is
// ignored, and Run returns no sooner than ReportHold after the last report.
func Run(ctx context.Context, opts Options) int {
	opts = withDefaults(opts)
	s := &supervisor{
		opts:     opts,
		out:      &lockedWriter{w: opts.Stdout},
		errw:     &lockedWriter{w: opts.Stderr},
		resultCh: make(chan struct{}, 1),
		readDone: make(chan struct{}),
		waitDone: make(chan struct{}),
	}
	if len(opts.Argv) == 0 {
		s.note("nothing to run: no command after --")
		return 2
	}
	if _, ok := dialectOf(opts.Agent); !ok {
		s.note("unknown agent %q", opts.Agent)
		return 2
	}
	code := s.run(ctx)
	s.holdReport()
	return code
}

func withDefaults(o Options) Options {
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	if o.ResultGrace <= 0 {
		o.ResultGrace = DefaultResultGrace
	}
	if o.WaitDelay <= 0 {
		o.WaitDelay = DefaultWaitDelay
	}
	if o.ReportHold <= 0 {
		o.ReportHold = DefaultReportHold
	}
	if o.KillGrace < 0 {
		o.KillGrace = 0
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.ListPanes == nil {
		o.ListPanes = tmux.ListWindowPaneProcs
	}
	if o.LookupLaunch == nil {
		o.LookupLaunch = func(context.Context, string) (string, string, error) {
			return "", "", errors.New("no run record lookup is available")
		}
	}
	if o.KillLaunch == nil {
		o.KillLaunch = sandbox.KillLaunch
	}
	if o.Stty == nil {
		o.Stty = defaultStty
	}
	return o
}

// lockedWriter serializes writes: the rendered stream, the "[cenci]" notes and
// KillLaunch's stderr come from different goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

type supervisor struct {
	opts Options
	out  io.Writer // rendered stream and notes
	errw io.Writer // the formatter's own writes to stderr
	cmd  *exec.Cmd

	mu        sync.Mutex // guards sawResult and resultErr, written by the reader
	sawResult bool
	resultErr bool // IsError of the last result seen

	// The last status report. run writes these before it starts the reader and
	// after the reader has returned, the reader in between, so no lock.
	reported   string
	reportedAt time.Time

	resultCh chan struct{} // a result was rendered (coalesced)
	readDone chan struct{} // closed when the reader has returned
	waitDone chan struct{} // closed when cmd.Wait has returned
}

func (s *supervisor) run(ctx context.Context) int {
	defer s.disableEcho()()

	pr, pw, err := os.Pipe()
	if err != nil {
		return s.startFailed(err)
	}
	defer func() { _ = pr.Close() }()

	// The child's stdout is the pipe's own file, not a Writer that os/exec
	// copies into: the reader sees EOF as soon as every holder of the pipe has
	// closed it, even while the child itself keeps running, and the formatter
	// bounds the drain after the child exits itself (see drain).
	s.cmd = exec.Command(s.opts.Argv[0], s.opts.Argv[1:]...)
	s.cmd.Stdin = nil // /dev/null
	s.cmd.Stdout = pw
	s.cmd.Stderr = s.opts.Stderr
	s.cmd.WaitDelay = s.opts.WaitDelay
	err = s.cmd.Start()
	_ = pw.Close() // the child holds its own copy now
	if err != nil {
		return s.startFailed(err)
	}

	s.report(stateWorking) // before the reader, so it precedes any outcome
	go s.read(pr)
	go func() {
		_ = s.cmd.Wait() // the exit status is read from cmd.ProcessState
		close(s.waitDone)
	}()

	s.supervise(ctx)
	s.drain(pr)
	return s.exitCode()
}

// startFailed notes and reports an agent that never ran and returns its exit
// code.
func (s *supervisor) startFailed(err error) int {
	s.note("could not start %s: %v", s.opts.Argv[0], err)
	s.report(stateError)
	return 1
}

// report writes one status report when reporting is on and the state changed,
// as a single write. A failure is ignored without a note: a status report never
// changes the run's output or exit code.
func (s *supervisor) report(state string) {
	if !s.opts.Report || state == s.reported {
		return
	}
	d, _ := dialectOf(s.opts.Agent) // Run refused an unknown agent
	_, _ = fmt.Fprintf(s.out, statusReport, state, d.app)
	s.reported, s.reportedAt = state, time.Now()
}

// holdReport waits until the last report is ReportHold old.
func (s *supervisor) holdReport() {
	if !s.reportedAt.IsZero() {
		time.Sleep(s.opts.ReportHold - time.Since(s.reportedAt))
	}
}

// read renders the child's output until EOF, recording and reporting its
// results. A read that fails for any reason other than the end of the stream is
// one note: the stream ending that way must not look like the agent finishing.
func (s *supervisor) read(r io.Reader) {
	defer close(s.readDone)
	d, _ := dialectOf(s.opts.Agent) // Run refused an unknown agent
	err := consume(r, s.out, d.render, func(res resultEvent) {
		s.mu.Lock()
		s.sawResult, s.resultErr = true, res.IsError
		s.mu.Unlock()
		if res.IsError {
			s.report(stateError)
		} else {
			s.report(stateDone)
		}
		select {
		case s.resultCh <- struct{}{}:
		default:
		}
	})
	if err != nil {
		s.note("stream read failed: %v", err)
	}
}

// supervise waits for the child to exit, stopping it when it lingers after its
// result or output, or when a signal arrives. The grace starts once, at the
// first result or at the end of the output, whichever comes first.
func (s *supervisor) supervise(ctx context.Context) {
	var (
		timer *time.Timer
		grace <-chan time.Time
	)
	startGrace := func() {
		if timer == nil {
			timer = time.NewTimer(s.opts.ResultGrace)
			grace = timer.C
		}
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	resultCh, readDone := s.resultCh, s.readDone
	for {
		select {
		case <-s.waitDone:
			return
		case <-resultCh:
			startGrace()
		case <-readDone:
			readDone = nil
			startGrace()
		case <-grace:
			s.stop(ctx)
			return
		case <-s.opts.Signals:
			s.stop(ctx)
			return
		case <-ctx.Done():
			s.stop(ctx)
			return
		}
	}
}

// stop ends the agent: under Sandbox the recorded launch first, then the host
// process with SIGTERM and, after KillGrace, SIGKILL. A host process that is
// already gone is not signaled.
func (s *supervisor) stop(ctx context.Context) {
	if s.opts.Sandbox {
		s.stopLaunch(ctx)
	}
	if s.awaitExit(0) {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	if s.awaitExit(s.opts.KillGrace) {
		return
	}
	_ = s.cmd.Process.Kill()
	if !s.awaitExit(s.opts.WaitDelay + postKillWait) {
		s.note("agent still running after SIGKILL")
	}
}

// awaitExit reports whether the child has exited, waiting up to d for it.
func (s *supervisor) awaitExit(d time.Duration) bool {
	select {
	case <-s.waitDone:
		return true
	default:
	}
	if d <= 0 {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-s.waitDone:
		return true
	case <-t.C:
		return false
	}
}

// stopLaunch kills the in-container agent of this worker's launch. Finding the
// launch and killing it share one bound, like the close path's kill,
// independently of ctx (which may be the reason for stopping). A failure is one
// note, without the launch ID, and never blocks the exit.
func (s *supervisor) stopLaunch(ctx context.Context) {
	kctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.opts.KillGrace+sandbox.CloseKillMargin)
	defer cancel()
	rt, container, id, err := s.launchTarget(kctx)
	if err != nil {
		s.note("in-container agent not stopped: %v", err)
		return
	}
	if err := s.opts.KillLaunch(kctx, rt, container, id, s.opts.KillGrace, io.Discard, s.errw); err != nil {
		s.note("in-container agent stop failed: %s", strings.ReplaceAll(err.Error(), id, "<launch id>"))
	}
}

// launchTarget names the launch to stop. With $TMUX or $TMUX_PANE set only the
// pane's tags name it; with neither, only the run record does. A source that
// fails never falls back to the other.
func (s *supervisor) launchTarget(ctx context.Context) (rt, container, id string, err error) {
	if s.opts.Getenv("TMUX") != "" || s.opts.Getenv("TMUX_PANE") != "" {
		return s.launchTags()
	}
	return s.recordedLaunch(ctx)
}

// recordedLaunch resolves $CENCI_RUN_LAUNCH_ID through the run record. The ID
// only selects the record: LookupLaunch answers for a verified run alone. The
// ID is checked before the lookup and its answer before the kill.
func (s *supervisor) recordedLaunch(ctx context.Context) (rt, container, id string, err error) {
	id = s.opts.Getenv(sandbox.RunLaunchIDEnvName)
	if !sandbox.ValidLaunchID(id) {
		return "", "", "", fmt.Errorf("not inside tmux, and $%s holds no valid launch id", sandbox.RunLaunchIDEnvName)
	}
	rt, container, err = s.opts.LookupLaunch(ctx, id)
	if err != nil {
		return "", "", "", err
	}
	if err := checkTarget("the run record", "", rt, container); err != nil {
		return "", "", "", err
	}
	return rt, container, id, nil
}

// checkTarget is the default-deny check on the container and runtime of a launch
// to stop, whichever source named them. The error names the source and never the
// refused value.
func checkTarget(source, field, rt, container string) error {
	switch {
	case !sandbox.ValidSandboxContainerName(container):
		return fmt.Errorf("%s has no valid container%s", source, field)
	case !sandbox.ValidLaunchRuntime(rt):
		return fmt.Errorf("%s has no valid runtime%s", source, field)
	}
	return nil
}

// launchTags reads this pane's launch triple through tmux's own pane_id/pane_pid
// reconciliation and validates it default-deny. The socket is the first field of
// $TMUX and the pane is $TMUX_PANE, both checked before they reach tmux (the same
// pair the launcher tags the pane with). Rows other than this pane's, and
// listing errors about them, do not matter. None of the recorded values appear in
// an error.
func (s *supervisor) launchTags() (rt, container, id string, err error) {
	env := s.opts.Getenv("TMUX")
	if env == "" {
		return "", "", "", errors.New("not running inside tmux ($TMUX is unset)")
	}
	socket, _, _ := strings.Cut(env, ",")
	if !sandbox.ValidSocketPath(socket) {
		return "", "", "", errors.New("$TMUX does not name a valid tmux socket")
	}
	pane := s.opts.Getenv("TMUX_PANE")
	if !sandbox.ValidPaneID(pane) {
		return "", "", "", errors.New("$TMUX_PANE is unset or not a pane id")
	}
	panes, listErr := s.opts.ListPanes(socket, pane)
	var row *tmux.PaneProc
	for i := range panes {
		if panes[i].PaneID == pane {
			row = &panes[i]
			break
		}
	}
	if row == nil {
		if listErr != nil {
			return "", "", "", fmt.Errorf("could not read the pane's launch tags: %w", listErr)
		}
		return "", "", "", errors.New("tmux does not list this pane")
	}
	if !sandbox.ValidLaunchID(row.LaunchID) {
		return "", "", "", errors.New("the pane has no valid launch id tag")
	}
	if err := checkTarget("the pane", " tag", row.Runtime, row.Container); err != nil {
		return "", "", "", err
	}
	return row.Runtime, row.Container, row.LaunchID, nil
}

// drain waits for the reader to finish rendering what the child wrote. After
// the child is gone a grandchild holding the pipe open could keep it from ever
// reaching EOF, so the wait is bounded by WaitDelay and then the read end is
// closed.
func (s *supervisor) drain(pr *os.File) {
	t := time.NewTimer(s.opts.WaitDelay)
	defer t.Stop()
	select {
	case <-s.readDone:
	case <-t.C:
		_ = pr.Close()
		<-s.readDone
	}
}

// exitCode derives the exit code from the last result seen. With none it
// reports how the run ended.
func (s *supervisor) exitCode() int {
	s.mu.Lock()
	saw, isErr := s.sawResult, s.resultErr
	s.mu.Unlock()
	switch {
	case saw && !isErr:
		return 0
	case saw:
		return 1
	}
	status := "still running"
	if s.awaitExit(0) && s.cmd.ProcessState != nil {
		status = s.cmd.ProcessState.String()
	}
	s.note("run ended without a result (%s)", status)
	s.report(stateError)
	return 1
}

// disableEcho turns terminal echo off when stdin is a terminal and returns the
// function that restores the saved state. A failure is one note; with nothing
// changed there is nothing to restore.
func (s *supervisor) disableEcho() func() {
	if !s.opts.Terminal {
		return func() {}
	}
	saved, err := s.opts.Stty("-g")
	if err == nil && saved == "" {
		err = errors.New("stty -g printed no state")
	}
	if err == nil {
		_, err = s.opts.Stty("-echo")
	}
	if err != nil {
		s.note("could not disable terminal echo: %v", err)
		return func() {}
	}
	return func() {
		if _, err := s.opts.Stty(saved); err != nil {
			s.note("could not restore terminal echo: %v", err)
		}
	}
}

// note prints one "[cenci]" line. Its text is flattened to a single line and
// stripped of control characters like everything else the pane receives: tmux
// and runtime errors can carry text the pane's own users wrote.
func (s *supervisor) note(format string, args ...any) {
	msg := strings.NewReplacer("\r\n", "; ", "\n", "; ").Replace(fmt.Sprintf(format, args...))
	_, _ = io.WriteString(s.out, "[cenci] "+clean(msg)+"\n")
}

// defaultStty runs the real stty against the process's own stdin, which is the
// terminal Terminal vouched for.
func defaultStty(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), sttyTimeout)
	defer cancel()
	var out, errBuf bytes.Buffer
	cmd := exec.CommandContext(ctx, "stty", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errBuf.String()); msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return strings.TrimSpace(out.String()), nil
}
