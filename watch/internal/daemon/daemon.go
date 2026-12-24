package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/config"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/detect"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/frontend"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/reap"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/windowproc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/worktreeclean"
	"github.com/matteobortolazzo/cenci/watch/v2/pkg/watch"
)

// windowKiller is the minimal seam the daemon needs to kill a tmux window on
// a pending-close match at SessionEnd. Production is (*tmux.ExecClient); kept
// as a small daemon-owned interface rather than growing frontend.Frontend or
// tmux.Client, mirroring internal/closecmd.windowKiller and the rationale
// documented on tmux.ExecClient.KillWindow (#522).
type windowKiller interface {
	KillWindow(socket, target string) error
}

// windowProcKiller kills the process tree behind a tmux window target before
// the window itself is killed (#1253), on the tmux server at socket (empty: the
// ambient server, #1430). Production is *windowproc.Killer.
type windowProcKiller interface {
	KillWindowProcesses(ctx context.Context, socket, target string) error
}

// Daemon manages the event-driven loop and per-session core state. All tmux
// interaction lives behind the injected frontend.
type Daemon struct {
	// Fingerprint of the currently observed Core endpoint. Only matching
	// local hook hints can be shown alongside its terminal addresses.
	herdrScope  string
	herdrEvents <-chan herdr.Observation
	herdrView   *watch.HerdrView
	// owned joins the launch records `cenci run` wrote to that observation
	// (#1907); see herdrowned.go.
	owned ownedState

	cfg                config.Config
	frontend           frontend.Frontend
	sessions           map[string]*frontend.SessionState // key: session ID (fallback "pane:<id>")
	ipc                *ipc.Server                       // nil if IPC not enabled
	events             <-chan ipc.HookEvent
	pendingCloses      <-chan ipc.PendingClose      // nil unless wired by attachReceiver (#522); loop skips this select case when nil
	nativeMeasurements <-chan ipc.NativeMeasurement // nil unless wired by attachReceiver (#1450); loop skips this select case when nil
	now                func() time.Time             // injectable clock for TTL tests
	reaper             reap.Reaper                  // triggers cenci sandbox reap-orphans on pane-gone sweep/startup (#292)
	killer             windowKiller                 // kills a pending-close window's target at SessionEnd (#522)

	// procKiller kills a pending-close window's process tree before killer runs
	// (#1253). Nil (newDaemon's default) skips it, so newDaemon-based tests never
	// touch real processes; Run installs the real windowproc.Killer.
	procKiller windowProcKiller
	// runOffLoop runs fn off the event loop with a ctx bounded by timeout
	// (#1253): the process kill waits out a SIGTERM->SIGKILL grace window and
	// runtime execs can hang, neither of which may stall d.loop. Production
	// (newDaemon) is a goroutine whose context derives from baseCtx;
	// newTestDaemon installs a synchronous runner.
	// fn must not touch d.sessions, d.pending or any other loop-owned field.
	runOffLoop func(timeout time.Duration, fn func(ctx context.Context))

	// closeGuard reports whether a window's ticket is still owned by a live
	// `cenci babysit` supervisor with CI not green, holding back a deferred
	// pending-close kill until it clears (#787). Production is
	// babysit.BlocksClose with an empty repo root: the daemon is
	// repo-agnostic (ipc.PendingClose carries no repo), so its match is by
	// ticket number alone — a benign cross-match across two repos
	// babysitting the same issue number only keeps a window open longer, and
	// `cenci close --force` overrides. The guard fails open on every state
	// read failure except a refused state file (errStateRefused: a symlink,
	// another user's, group- or other-writable or over-size file), which may
	// belong to a live supervisor and holds the close with the path-free
	// `babysit state refused ... remove it by hand` reason (#1985); `cenci
	// close --force` bypasses it. Nil disables the guard entirely (tests).
	closeGuard func(ticket string) (bool, string)

	// refusedHoldLogged is checkCloseGuard's logged-once memory; loop-owned.
	refusedHoldLogged bool

	// pending is the in-memory pending-close registry (#522), keyed by
	// (tmux socket, stable pane ID): the pane identity closecmd kills by, on the
	// server it lives on, since pane ids repeat across servers (#1430). Dropped on
	// daemon restart, per plan assumption; pruned when the owning session is
	// removed (runSweep/ttlSweep) to bound growth from windows closed by
	// other means.
	pending map[pendingKey]*pendingCloseEntry

	// attention is the reconciler's overlay of synthetic "failed"/"escalated"
	// windows (#46, extended by #826). It is appended to every snapshot
	// until the next overlay replaces it. Empty when the embedded dispatch
	// loop is disabled.
	attention []ipc.WindowState

	// headroom is the reconciler's per-agent-type token-budget headroom
	// overlay (#169), carried alongside attention on the same channel. Empty
	// when the embedded dispatch loop is disabled or no AgentLimits are
	// configured.
	headroom map[string]float64

	// dispatch is the embedded fleet dispatch loop's live state (#220),
	// carried alongside attention on the same channel. Nil until the loop's
	// first publish.
	dispatch *watch.DispatchState

	// Babysit attention scan seam and state (#1711); see babysitattention.go.
	// babysitHolds lists the supervisors in the launch-target hold from the babysit
	// state files. It is nil (newDaemon's default) so newDaemon-based tests never
	// read the state directory; installHostSeams installs babysit.TargetHolds.
	// babysitAttention is the scan's synthetic "failed" entries, kept apart from
	// attention so the dispatch loop's updates never replace them. All the other
	// babysit* scan fields are loop-owned; the worker reports through
	// babysitResults (see runPass).
	babysitHolds      func(stateDirOverride string) ([]babysit.TargetHold, []string, error)
	babysitAttention  []ipc.WindowState
	babysitInFlight   bool
	babysitResults    chan babysitScan
	babysitUnreadable map[string]bool
	babysitScanErr    string

	// Babysit recovery scan seam and state (#1850); see babysitrecover.go.
	// babysitRecover restarts the lost supervisors and reports them. It is nil
	// (newDaemon's default) so newDaemon-based tests never scan; installHostSeams
	// installs babysit.NewRecovery(d.armReservations.admit).Scan, except in a sandbox or
	// a supervisor's environment. babysitRecovery is the latest summary. The
	// in-flight, started, follow-up, overrun and error fields are loop-owned; the worker reports
	// through babysitRecoverResults (see runPass), and any goroutine may wake the loop
	// through babysitRecoverWake (capacity 1, so wakes coalesce).
	babysitRecover         func(ctx context.Context) (babysit.RecoveryReport, error)
	babysitRecovery        *watch.BabysitRecovery
	babysitRecoverResults  chan babysitRecoverResult
	babysitRecoverWake     chan struct{}
	babysitRecoverInFlight bool
	babysitRecoverStarted  time.Time
	babysitRecoverFollowUp bool
	babysitRecoverOverrun  bool
	babysitRecoverErr      string
	// babysitRecoverPersist writes the full summary to the host-private file (#1937),
	// because the broadcast carries the counts only. It is nil in newDaemon, so a
	// newDaemon-based test never writes the state directory, and installHostSeams installs
	// it beside the scan, under the same gate.
	babysitRecoverPersist  func(*watch.BabysitRecovery) error
	babysitRecoverWriteErr string

	// armSpawn is the injectable seam a validated babysit-arm request (#1094)
	// delegates to, mirroring closeGuard/killer/reaper. It executes on the
	// ipc.EventReceiver's connection goroutine (see handleArmRequest), not
	// d.loop, so it must stay pure/bounded over immutable daemon state.
	// Production defaults to defaultArmSpawn (nacks every request with
	// ReasonHostRepoResolutionUnavailable); Run installs the real seam,
	// d.hostArmSpawn (armspawn.go), so newDaemon-based tests keep defaulting
	// to defaultArmSpawn and never shell out.
	armSpawn func(ipc.ArmRequest) ipc.ArmResponse

	// armCapable is the injected built-in capability predicate (#1215). It
	// cannot be run.BuiltinCapability directly because internal/run imports
	// this package. Nil (newDaemon's default) must refuse every arm request.
	armCapable func(agent, workflow string) bool

	// baseCtx is the context loop runs under, recorded so the production
	// runOffLoop derives every worker's context from it: cancelling the daemon
	// cancels in-flight off-loop work, and an irreversible step re-checks it (#1458).
	// Loop-owned; nil outside loop (tests that call handleEvent directly), which
	// means context.Background().
	baseCtx context.Context

	// Window-cleanup pass seams and state (#1251); see windowcleanup.go.
	// cleanupReader is nil (newDaemon's default) so the pass does nothing and
	// newDaemon-based tests never shell out to gh; installHostSeams installs the
	// real reader and resolver factory. cleanupInFlight is loop-owned; the worker
	// reports through cleanupResults (see runPass).
	//
	// cleanupInventory and cleanupRevalidate (#1458) are the retained-window
	// readers: the per-socket inventory the worker turns into untracked candidates,
	// and the re-read of one window by pane id that the kill revalidates against.
	// Both are nil in newDaemon, so newDaemon-based tests never shell out to tmux;
	// installHostSeams installs tmux.ListCleanupInventory and tmux.ReadCleanupWindow.
	cleanupReader      ticketReader
	newCleanupResolver func() repoResolver
	cleanupEnabled     func(toplevel string) (bool, error)
	cleanupInventory   func(socket string) (tmux.CleanupInventory, error)
	cleanupRevalidate  func(socket, pane string) (tmux.CleanupWindow, error)
	cleanupInFlight    bool
	cleanupResults     chan windowCleanupResult

	// Worktree-cleanup pass seams and state (#1267); see worktreecleanup.go.
	// worktreeReader is nil (newDaemon's default) so the pass does nothing and
	// newDaemon-based tests never shell out to gh, git or tmux; installHostSeams
	// installs the real reader, resolver factory, tmux pane lister, sandbox gate
	// and default paths. worktreeInFlight is loop-owned; the evaluate worker reports
	// through worktreeEvalResults (see runPass) and the remove worker through
	// worktreeRemoveDone, a channel of capacity 1.
	worktreeReader         outcomeReader
	worktreeBabysit        func(ticket string) (blocked bool, reason string, err error)
	newWorktreeResolver    func() repoResolver
	worktreeListPanes      func() ([]tmux.LivePane, error)
	worktreeInSandbox      func() bool
	worktreeRegistryPath   string
	worktreeUserConfigPath string
	worktreeInFlight       bool
	worktreeEvalResults    chan worktreeEvalResult
	worktreeRemoveDone     chan struct{}
	// worktreeRunHolds is the loop-owned on-change memory of the worktrees an
	// owned run holds (logRunHolds).
	worktreeRunHolds map[string]string

	// armLimiter is hostArmSpawn's mutex-guarded token bucket (armspawn.go),
	// gating the whole arm path -- before pane/repo resolution, not just the
	// fork (#1095 Decisions). Its zero value is a full bucket on first use.
	// Reached only from the ipc.EventReceiver connection goroutine (see
	// hostArmSpawn); it must never touch d.sessions/d.pending/d.attention or
	// any d.loop-owned field.
	armLimiter armTokenBucket

	// armReservations holds hostArmSpawn's admitted arms whose supervisor is
	// not yet visible in the babysit state directory, counted toward the
	// per-repo and per-host live-supervisor caps (armspawn.go, #1135). Its
	// zero value holds none. Same rules as armLimiter: mutex-guarded, reached
	// from the ipc.EventReceiver connection goroutine (hostArmSpawn) and from the
	// babysit recovery scan's goroutine (#1850), and it must never touch
	// d.sessions/d.pending/d.attention or any d.loop-owned field.
	armReservations armReservations

	// ctlLimiter is the babysit-stop / babysit-status token bucket (#1390),
	// separate from armLimiter so a looping container cannot exhaust one
	// through the other. Same tunables (armBucketBurst, armBucketRefill) and
	// the same rules: mutex-guarded, reached only from the connection
	// goroutine, never touching a d.loop-owned field.
	ctlLimiter armTokenBucket

	// bindLimiter is the codex-bind token bucket (#1529), separate from the
	// arm and control buckets, under the same rules: mutex-guarded and taken
	// only on the connection goroutine (handleBind).
	bindLimiter armTokenBucket

	// binds carries a validated bind from the connection goroutine to the
	// loop, which owns d.sessions and applies it (applyBind, #1529). Each call
	// carries its own buffered reply channel, so the loop never blocks on a
	// handler that gave up waiting.
	binds chan bindCall

	// babysitStop and babysitStatus are the injectable seams a validated,
	// launch-verified stop/status request delegates to (#1390, #1835). They run
	// on the connection goroutine. newDaemon leaves them inert (they report
	// "babysit control unavailable"); installHostSeams wires the real
	// babysit.StopForwarded/StatusForwarded, which read and remove host state
	// and signal host processes, refusing a state recorded for another repo.
	babysitStop   func(repo string, pr int) error
	babysitStatus func(repo string, pr int) (ipc.BabysitStatus, error)

	// babysitLaunchLookup finds the Active refine-run record carrying a paneless
	// stop/status request's launch ID (#1835, refinerun.Store.LookupLaunch). It
	// runs on the connection goroutine. newDaemon leaves it inert (never a match,
	// so a paneless request is refused with the launch-unverified reason);
	// installHostSeams wires the real store, resolved on each call.
	babysitLaunchLookup func(ctx context.Context, launchID string) (refinerun.LaunchMatch, error)

	// tmuxSocketDir resolves the directory a hook event's tmux_socket must live
	// directly under to be trusted (#1429). Production is tmux.TrustedSocketDir;
	// tests point it at a 0700 fixture directory.
	tmuxSocketDir func() (string, error)

	// tmuxSocketFile checks that a trusted tmux_socket exists as a Unix socket
	// owned by the daemon's uid (#1462). Production is tmux.CheckSocketFile;
	// tests stub it to accept, or restore the real check over a real listener.
	tmuxSocketFile func(socket string) error
}

// newDaemon creates a Daemon with the given dependencies.
func newDaemon(cfg config.Config, fe frontend.Frontend, events <-chan ipc.HookEvent, reaper reap.Reaper) *Daemon {
	d := &Daemon{
		cfg:      cfg,
		frontend: fe,
		sessions: make(map[string]*frontend.SessionState),
		events:   events,
		now:      time.Now,
		reaper:   reaper,
		killer:   &tmux.ExecClient{},
		pending:  make(map[pendingKey]*pendingCloseEntry),
		binds:    make(chan bindCall),
		owned:    newOwnedState(),
		// procKiller stays nil here: Run installs the real one.
		closeGuard: func(ticket string) (bool, string) {
			return babysit.BlocksClose(ticket, "", "")
		},
		armSpawn:            defaultArmSpawn,
		babysitStop:         defaultBabysitStop,
		babysitStatus:       defaultBabysitStatus,
		babysitLaunchLookup: defaultBabysitLaunchLookup,
		tmuxSocketDir:       tmux.TrustedSocketDir,
		tmuxSocketFile:      tmux.CheckSocketFile,
		// cleanupReader, cleanupInventory and cleanupRevalidate stay nil here:
		// installHostSeams installs the real ones.
		cleanupEnabled: ticketstate.CleanupEnabled,
		cleanupResults: make(chan windowCleanupResult, 1),
		// babysitHolds stays nil here: installHostSeams installs the real scanner.
		babysitResults: make(chan babysitScan, 1),
		// babysitRecover stays nil here too: installHostSeams installs the real scan.
		babysitRecoverResults: make(chan babysitRecoverResult, 1),
		babysitRecoverWake:    make(chan struct{}, 1),
		// worktreeReader stays nil here: installHostSeams installs the real one.
		// The pass reads babysit state fail-closed, unlike closeGuard (#1300).
		worktreeBabysit:     strictBabysit,
		worktreeEvalResults: make(chan worktreeEvalResult, 1),
		worktreeRemoveDone:  make(chan struct{}, 1),
	}
	d.runOffLoop = d.runInGoroutine
	return d
}

// attachReceiver wires the event receiver's side channels into the daemon: the
// pending-close registrations (#522) and the native measurements (#1450). Run
// and the end-to-end measurement test both use it, so a channel the loop reads
// can never be left unwired.
func (d *Daemon) attachReceiver(recv *ipc.EventReceiver) {
	d.pendingCloses = recv.PendingCloses()
	d.nativeMeasurements = recv.NativeMeasurements()
}

// installHostSeams installs the daemon's real host-side seams, the ones that
// shell out or signal processes: the babysit-arm resolver/spawn (#1095), its
// capability predicate (#1215), the babysit-stop / babysit-status seams
// (#1390) and their refine-run launch lookup (#1835;
// TestInstallHostSeams_InstallsTheRealBabysitControlSeams pins all three),
// and the window-process killer (#1253, its diagnostics going to the daemon
// log), and the window-cleanup pass's ticket reader and resolver factory
// (#1251) with its retained-window inventory and revalidation readers (#1458),
// and the worktree-cleanup pass's outcome reader, resolver factory,
// tmux pane lister, sandbox gate and registry and user-config paths (#1267),
// and the babysit attention scan's hold reader (#1711), and the babysit recovery
// scan (#1850), admitted through the arm caps and left unwired in a sandbox or a
// supervisor's environment, with its host-private summary writer (#1937), wired and
// gated the same way, and the owned Herdr runs' record listing and start check
// (#1907; TestInstallHostSeams_WiresOwnedRunsOutsideASandboxOnly pins both and
// their sandbox gate).
// newDaemon leaves them inert -- the arm and stop/status seams nack, the launch
// lookup never matches, procKiller, cleanupReader, cleanupInventory, cleanupRevalidate,
// babysitHolds, babysitRecover, babysitRecoverPersist, owned.list, owned.legacy,
// owned.sameProcess and worktreeReader are nil -- so newDaemon-based
// tests never shell out, read the babysit state directory or signal real
// processes. Run is the only production caller,
// and TestInstallHostSeams_InstallsTheRealProcessKiller,
// TestInstallHostSeams_InstallsTheRealTicketReader,
// TestInstallHostSeams_InstallsTheRealBabysitHoldScanner,
// TestInstallHostSeams_InstallsTheRealBabysitRecoveryScan and
// TestInstallHostSeams_InstallsTheRealWorktreeCleanupSeams pin that it wires the
// real ones, so dropping any cannot go unnoticed.
func (d *Daemon) installHostSeams(armCapable func(agent, workflow string) bool) {
	d.armSpawn = d.hostArmSpawn
	d.armCapable = armCapable
	d.babysitStop = hostBabysitStop
	d.babysitStatus = hostBabysitStatus
	d.babysitLaunchLookup = hostBabysitLaunchLookup
	d.procKiller = windowproc.New(log.Writer())
	d.cleanupReader = &ticketstate.Reader{}
	d.newCleanupResolver = func() repoResolver { return &ticketstate.Resolver{} }
	d.cleanupInventory = tmux.ListCleanupInventory
	d.cleanupRevalidate = tmux.ReadCleanupWindow
	d.babysitHolds = babysit.TargetHolds
	// A start refuses in a sandbox and under a supervisor's environment (a daemon a
	// supervisor's `cenci run` autostarted inherits it), but only after its claim and
	// attempt were written: gate the whole scan, not the start (#1850).
	// A gated daemon recovers nothing for its whole life and publishes no summary, so
	// it logs the reason once, here, where `cenci status` cannot say it.
	switch {
	case os.Getenv("CENCI_SANDBOX") == "1":
		log.Printf("babysit-recovery: disabled (sandbox)")
	case os.Getenv("CENCI_BABYSIT_SUPERVISOR") != "":
		log.Printf("babysit-recovery: disabled (CENCI_BABYSIT_SUPERVISOR is set)")
	default:
		d.babysitRecover = babysit.NewRecovery(d.armReservations.admit).Scan
		d.babysitRecoverPersist = func(s *watch.BabysitRecovery) error {
			return writeBabysitRecoveryFile(BabysitRecoveryDir(), s)
		}
	}
	// A sandbox has neither the host's launch records nor its processes.
	if os.Getenv("CENCI_SANDBOX") != "1" {
		d.owned.list, d.owned.sameProcess = hostOwnedRuns, refinerun.SameProcess
		d.owned.legacy = hostLegacyHolds
	}
	d.worktreeReader = &ticketstate.Reader{}
	d.newWorktreeResolver = func() repoResolver { return &ticketstate.Resolver{} }
	d.worktreeListPanes = tmux.ListLivePanes
	d.worktreeInSandbox = func() bool { return os.Getenv("CENCI_SANDBOX") == "1" }
	d.worktreeRegistryPath = worktreeclean.DefaultRegistryPath()
	d.worktreeUserConfigPath = worktreeclean.DefaultUserConfigPath()
}

// runInGoroutine is the production Daemon.runOffLoop: fn runs on its own
// goroutine with a context that expires after timeout, or when the daemon's loop
// context (baseCtx) is cancelled, whichever comes first. It is called on the
// loop, the only writer of baseCtx.
func (d *Daemon) runInGoroutine(timeout time.Duration, fn func(ctx context.Context)) {
	parent := d.baseCtx
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		fn(ctx)
	}()
}

// runPass starts one off-loop pass: run on a worker under timeout, its result handed
// to the loop through results. It runs on the loop, the only writer of *inFlight, and
// returns false, starting nothing, while the previous pass has not been applied yet.
//
// The result is sent in a defer so the loop's in-flight flag always clears; results
// has a capacity of 1, so the send never blocks, even after the loop has exited. A
// panic in run is recovered before that send and becomes failed(panic: <value>), so
// the loop applies it like any other failed pass (and a babysit pass keeps its previous
// state) instead of the daemon crashing, or the loop reading a zero result as a success.
// The panic text carries no stack, so logOnce still collapses a repeated one. failed
// may run on the worker: it must touch no loop-owned state.
func runPass[R any](d *Daemon, timeout time.Duration, inFlight *bool, results chan<- R, run func(context.Context) R, failed func(error) R) bool {
	if *inFlight {
		return false
	}
	*inFlight = true
	d.runOffLoop(timeout, func(ctx context.Context) {
		var res R
		defer func() { results <- res }()
		defer func() {
			if p := recover(); p != nil {
				res = failed(fmt.Errorf("panic: %v", p))
			}
		}()
		res = run(ctx)
	})
	return true
}

// optionalTicker is a ticker that is off for a non-positive interval: it returns a nil
// channel, which a select never receives from, and a no-op stop.
func optionalTicker(interval time.Duration) (<-chan time.Time, func()) {
	if interval <= 0 {
		return nil, func() {}
	}
	t := time.NewTicker(interval)
	return t.C, t.Stop
}

// logOnce logs err through format (one %v verb) unless it has the same text as the
// last one logged, which *last remembers (raw, so a repeat still collapses). The
// logged text goes through logText, so a recovered panic or an error carrying a
// control character or a URL cannot forge a log line or leak a credential. A nil
// err forgets it, so the same failure logs again after a success. It runs on the
// loop.
func logOnce(last *string, err error, format string) {
	if err == nil {
		*last = ""
		return
	}
	if msg := err.Error(); msg != *last {
		log.Printf(format, logText(msg))
		*last = msg
	}
}

// Run starts the event-driven daemon with the given interactive frontend.
// It blocks until ctx is cancelled, then cleans up. attention is the optional
// channel of reconciler failure overlays (#46); pass nil to leave the daemon's
// behavior unchanged. onStarted, if non-nil, is invoked once every listener
// (event socket, and broadcast socket when configured) is successfully bound
// — i.e. once this call has become the one live daemon — and before the main
// loop blocks. It is never invoked on the "already running" no-op path below,
// so a caller that writes a PID file from onStarted never clobbers a
// different, already-running daemon's PID file. armCapable is the built-in
// capability query babysit-arm requests are gated on (#1215); nil refuses every
// arm request.
func Run(ctx context.Context, cfg config.Config, fe frontend.Frontend, attention <-chan ipc.AttentionUpdate, onStarted func(), armCapable func(agent, workflow string) bool) error {
	// Start event receiver.
	recv, err := ipc.NewEventReceiver(cfg.EventSocketPath)
	if err != nil {
		if errors.Is(err, ipc.ErrAlreadyRunning) {
			log.Printf("daemon already running; nothing to do")
			return nil
		}
		return err
	}
	defer func() { _ = recv.Close() }()
	if cfg.Verbose {
		log.Printf("event socket: %s", cfg.EventSocketPath)
	}

	usingDefaults := cfg.EventSocketPath == ipc.DefaultEventSocketPath() || cfg.SocketPath == ipc.DefaultSocketPath()
	if res, rerr := watch.ResolveSocketDir(); rerr == nil {
		if msg := socketTierWarning(res, usingDefaults); msg != "" {
			log.Print(msg)
		}
	} else {
		log.Printf("warning: could not evaluate socket-dir resolution for startup warning: %v", rerr)
	}

	d := newDaemon(cfg, fe, recv.Events(), reap.NewExecReaper(cfg.Verbose))
	d.attachReceiver(recv)
	// Install the real host-side seams (#1095, #1253): newDaemon's constructor
	// keeps its inert defaults so newDaemon-based tests never shell out or
	// signal real processes, and only a live Run installs the real ones.
	d.installHostSeams(armCapable)
	// Install the arm, babysit stop/status and bind handlers before Accept
	// starts serving connections (#1094, #1390, #1529): nothing between NewEventReceiver
	// and Accept depends on accepting, and a nil handler still nacks, but
	// installing them first keeps the window where a request could race an
	// unset handler at zero rather than merely small.
	recv.SetArmHandler(d.handleArmRequest)
	recv.SetBabysitStopHandler(d.handleBabysitStop)
	recv.SetBabysitStatusHandler(d.handleBabysitStatus)
	recv.SetBindHandler(d.handleBind)
	go recv.Accept(ctx)

	if cfg.SocketPath != "" {
		srv, err := ipc.NewServer(cfg.SocketPath)
		if err != nil {
			return err
		}
		d.ipc = srv
		d.herdrEvents = herdr.Observe(ctx)
		go srv.Accept(ctx)
		defer func() { _ = srv.Close() }()
		if cfg.Verbose {
			log.Printf("broadcast socket: %s", cfg.SocketPath)
		}
	}
	if onStarted != nil {
		onStarted()
	}
	return d.loop(ctx, attention)
}

// socketTierWarning decides whether the daemon's startup warning should
// fire, given the winning tier of watch.ResolveSocketDir() and whether the
// caller is using the default socket paths (usingDefaults mirrors the
// pre-existing guard: an operator who explicitly passed
// -socket/-event-socket has opted out of the default path entirely, so
// landing on the /tmp tier is expected and must not warn). Only a
// resolution that landed on the tmp tier is worth flagging — the override
// and state tiers are both secure, XDG/CENCI_SOCKET_DIR-aware locations. It
// is a pure function (no I/O) so it is unit-testable without running Run().
func socketTierWarning(res watch.SocketDirResolution, usingDefaults bool) string {
	if !usingDefaults || res.Tier != watch.TierTmp {
		return ""
	}
	return fmt.Sprintf("warning: socket dir resolution fell back to /tmp (%s); socket paths are less secure on multi-user systems", res.Reason)
}

// loop is the main event-driven loop. The attention channel is always live
// now (main.go always constructs a non-nil channel and always starts
// RunCombinedLoop, per #220); disabled dispatch state flows through
// u.Dispatch.Enabled rather than through a nil channel.
func (d *Daemon) loop(ctx context.Context, attention <-chan ipc.AttentionUpdate) error {
	d.baseCtx = ctx
	d.reapOnStartup()

	sweep := time.NewTicker(d.cfg.SweepInterval)
	defer sweep.Stop()

	// Periodic orphan-reap backstop (#1171). A non-positive interval leaves
	// reapC nil (see optionalTicker), so the select case is never selectable -- a
	// real off switch rather than a very fast tick.
	reapC, stopReap := optionalTicker(d.cfg.ReapInterval)
	defer stopReap()

	// Finished-ticket window-cleanup pass (#1251), on its own interval and never
	// on the sweep tick. A non-positive interval leaves cleanupC nil, as for reapC.
	cleanupC, stopCleanup := optionalTicker(d.cfg.WindowCleanupInterval)
	defer stopCleanup()

	// Finished/stale worktree-cleanup pass (#1267), on its own interval and never
	// on the sweep tick, and with no startup pass: the first one runs at the first
	// tick. A non-positive interval leaves worktreeC nil, as for reapC.
	worktreeC, stopWorktree := optionalTicker(d.cfg.WorktreeCleanupInterval)
	defer stopWorktree()

	// Babysit attention scan (#1711): one scan at loop start, so a hold that predates
	// the daemon shows at once, then one per interval. A non-positive interval keeps
	// only the startup scan. The seam is nil until installHostSeams, which makes
	// both a no-op.
	babysitC, stopBabysit := optionalTicker(babysitAttentionInterval)
	defer stopBabysit()
	d.startBabysitAttention()

	// Babysit recovery scan (#1850): one scan at loop start, then one per interval and
	// one per coalesced wake. A non-positive interval keeps the startup scan and the
	// wakes. The seam is nil until installHostSeams, which makes all of it a no-op.
	recoverC, stopRecover := optionalTicker(babysitRecoverInterval)
	defer stopRecover()
	d.startBabysitRecovery()

	for {
		select {
		case <-ctx.Done():
			d.cleanup()
			return nil
		case event := <-d.events:
			d.handleEvent(event)
		case observation, open := <-d.herdrEvents:
			if !open {
				d.herdrEvents = nil
				continue
			}
			d.applyHerdr(observation)
		case res := <-d.owned.results:
			d.applyOwned(res)
		case pc := <-d.pendingCloses:
			d.registerPendingClose(pc)
		case m := <-d.nativeMeasurements:
			d.applyNativeMeasurement(m)
		case call := <-d.binds:
			call.reply <- d.applyBind(call.req)
		case <-sweep.C:
			d.runSweep()
		case <-reapC:
			d.triggerReap()
		case <-cleanupC:
			d.startWindowCleanup()
		case res := <-d.cleanupResults:
			d.applyWindowCleanup(res)
		case <-babysitC:
			d.startBabysitAttention()
		case res := <-d.babysitResults:
			d.applyBabysitAttention(res)
		case <-recoverC:
			d.tickBabysitRecovery()
		case <-d.babysitRecoverWake:
			d.serveBabysitRecoveryWake()
		case res := <-d.babysitRecoverResults:
			d.finishBabysitRecovery(res)
		case <-worktreeC:
			d.startWorktreeCleanup()
		case res := <-d.worktreeEvalResults:
			d.applyWorktreeGuards(res)
		case <-d.worktreeRemoveDone:
			d.finishWorktreeCleanup()
		case u := <-attention:
			d.attention = u.Windows
			d.headroom = u.Headroom
			d.dispatch = u.Dispatch
			d.frontend.RenderHeadroom(u.Headroom)
			d.broadcast()
		}
	}
}

// applyHerdr folds one Core observation into the display view and the owned runs.
func (d *Daemon) applyHerdr(observation herdr.Observation) {
	scope, view := herdr.TerminalScope(observation.Endpoint), projectHerdr(observation)
	d.retireHerdrHints(scope, view)
	d.herdrScope, d.herdrView = scope, view
	d.owned.view = observation
	d.reconcileOwned()
	d.broadcast()
}

// runSweep runs the frontend sweep and the paneless TTL sweep, applying the
// resulting core-state changes and broadcasting once if anything changed. If
// any action in this pass flagged PaneGone, the orphan reaper is triggered
// exactly once for the whole pass (#292 AC1), not once per action.
func (d *Daemon) runSweep() {
	// Resolve WindowInfo for every in-scope session *before* calling Sweep:
	// Sweep's own stale-window cleanup already tears down (forgets) a
	// pane-gone window's tracking state internally, so resolving afterward
	// would always see nil and silently no-op the pending-close prune below
	// (#522).
	preSweep := make(map[string]*frontend.WindowInfo, len(d.sessions))
	for key := range d.sessions {
		preSweep[key] = d.frontend.WindowInfo(key)
	}

	actions := d.frontend.Sweep(d.sessions)
	changed := len(actions) > 0
	paneGone := false
	for _, a := range actions {
		if a.PaneGone {
			paneGone = true
		}
		sess := d.sessions[a.SessionKey]
		if sess == nil {
			continue
		}
		if a.Remove {
			d.prunePendingCloseForWindow(preSweep[a.SessionKey])
			delete(d.sessions, a.SessionKey)
			continue
		}
		if a.NewStatus != detect.StatusUnknown {
			sess.Status = a.NewStatus
			sess.TaskName = a.NewTask
			sess.AttentionSource = a.AttentionSource
			// A sweep that moves the session out of running has resolved the
			// turn the hold was covering — the expired-hold release (#1079)
			// and the ESC backstop both land here — so the hold ends with it.
			// Leaving it set would suppress the ESC backstop for the session's
			// whole remaining life.
			if a.NewStatus != detect.StatusRunning {
				sess.BackgroundHold = false
				sess.BackgroundTasksActive = false
			}
			if d.cfg.Verbose && a.AttentionSource != "" {
				log.Printf("attention: session=%s source=%s", a.SessionKey, a.AttentionSource)
			}
		}
	}
	if paneGone {
		d.triggerReap()
	}
	if d.backgroundHoldSweep() {
		changed = true
	}
	if d.ttlSweep() {
		changed = true
	}
	// Re-check pending-closes held back by the babysit guard *after* the
	// prune above, so an entry whose window has already disappeared is
	// reclaimed rather than retried against a dead target (#787).
	d.retryBlockedPendingCloses()
	// The sweep can change a linked hook session, and it is what starts an owned
	// pass whose retry came due while Core was quiet.
	d.reconcileOwned()
	if changed {
		d.broadcast()
	}
}

// reapOnStartup triggers one reap pass at daemon startup, covering panes that
// closed while the daemon was down or restarting (#292 AC2). Window state is
// in-memory only, so the live sweep alone has a restart blind spot.
func (d *Daemon) reapOnStartup() {
	d.triggerReap()
}

// triggerReap fires one orphan-reap pass if a reaper is wired. Every trigger
// goes through here: startup (#292 AC2), the pane-gone sweep (#292 AC1), the
// periodic backstop, and SessionEnd teardown (both #1171). Extra passes are
// safe by construction -- ReapOrphans only kills a process whose own launch
// (or, for one without a launch ID, (socket, pane) pair) is already dead -- so
// the cost of an unnecessary trigger is one container scan, while a missing one
// strands a live process until the daemon restarts. Reap() is itself single-flight and async
// (internal/reap), so concurrent triggers coalesce.
func (d *Daemon) triggerReap() {
	if d.reaper != nil {
		d.reaper.Reap()
	}
}

// backgroundHoldSweep releases paneless timer-only/legacy background holds
// that have gone silent past frontend.BackgroundHoldTTL, marking them done — the
// core-side half of the release the tmux sweep performs for pane-backed
// windows (#1079). Paneless sessions (sandboxed or plain-terminal agents) have
// no frontend to sweep them, yet they surface in `cenci status` and every
// read-only widget exactly like tmux-backed ones, so a stuck hold is just as
// visible there. Reports whether any session changed.
func (d *Daemon) backgroundHoldSweep() bool {
	now := d.now()
	changed := false
	for key, sess := range d.sessions {
		if sess.TmuxPane != "" || !sess.BackgroundHold || sess.Status != detect.StatusRunning {
			continue
		}
		if sess.BackgroundTasksActive || now.Sub(sess.LastEvent) < frontend.BackgroundHoldTTL {
			continue
		}
		if d.cfg.Verbose {
			log.Printf("sweep: paneless session %s background hold expired after %s of silence, setting done", key, frontend.BackgroundHoldTTL)
		}
		sess.Status = detect.StatusDone
		sess.BackgroundHold = false
		changed = true
	}
	return changed
}

// ttlSweep expires paneless sessions that have been idle past the configured
// TTL. Pane-backed sessions are covered by the tmux pane sweep instead.
// Reports whether any session was removed.
func (d *Daemon) ttlSweep() bool {
	if d.cfg.SessionTTL <= 0 {
		return false
	}
	now := d.now()
	changed := false
	for key, sess := range d.sessions {
		if sess.TmuxPane != "" {
			continue
		}
		if now.Sub(sess.LastEvent) > d.cfg.SessionTTL {
			if d.cfg.Verbose {
				log.Printf("sweep: paneless session %s idle past TTL, removing", key)
			}
			d.prunePendingCloseForWindow(d.frontend.WindowInfo(key))
			delete(d.sessions, key)
			changed = true
		}
	}
	return changed
}

// cleanup releases all frontend presentation state (restores tmux windows).
func (d *Daemon) cleanup() {
	d.frontend.Cleanup(d.sessions)
}
