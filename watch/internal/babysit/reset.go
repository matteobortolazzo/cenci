package babysit

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/tmux"
)

// ErrAgentRefused: the recorded agent may not be re-armed (a disabled agent,
// or one missing an arm-time workflow). The check runs before any write or
// signal, so nothing was changed.
var ErrAgentRefused = errors.New("recorded agent refused")

// resetExitWait bounds how long Reset waits for a SIGTERMed supervisor to
// exit, and resetPollInterval is how often it re-checks. Both are test seams.
var (
	resetExitWait     = 10 * time.Second
	resetPollInterval = 100 * time.Millisecond
)

// defaultResetInterval re-arms a state that recorded no interval.
const defaultResetInterval = 15 * time.Minute

// Reset zeroes the retry budget of the paused (or live) supervisor for pr and
// re-arms it with the settings recorded in its state (#1391). It is host-only:
// a reset lifts fixCap, the bound on automated repair launches, so it refuses
// inside a sandbox and no event-socket kind or daemon handler carries it. It is
// ResetTo with no launch target.
//
// Only twelve fields are cleared: the five budget fields (ciFixAttempts,
// ciRepairPending, lastRepairedCiHeadSha, conflictFixAttempts,
// conflictNotifiedHeadSha), the two CI-cap episode markers (ciRepairPaused,
// ciCapNotified, #1456), the ci-repair tracking marker (ciRepairTracked,
// #1457), so a legacy same-head hold ends too, the branch-update record
// (branchUpdate, #1475), which re-arms an exhausted or unsupported update and
// lets the pair it was left at be tried once more, and the three launch-target
// hold fields (targetGoneTicks, holdReason, holdDetail, #1711); feedback
// bookkeeping and conflictRepairHeadSha are kept. A CI-paused supervisor keeps its
// pid while paused, so a recorded pid has three outcomes (#1490):
//   - owned and live: statePIDVerified confirms it (processOwned, the recorded
//     start time and the supervisor's command line), it is verified again just
//     before the signal, sent SIGTERM and awaited for resetExitWait.
//   - gone: it is not confirmed and processGone proves the pid no longer
//     exists (ESRCH), e.g. after a reboot. Nothing is signalled; the stale lock
//     is cleared (unless it names a live supervisor for the PR or cannot be
//     parsed, which refuses with "supervisor already running"), a stderr note
//     says so, and the reset carries on as if no pid were recorded.
//   - live but not ours: any other probe result is refused ("refusing to
//     signal pid") with state and lock untouched.
//
// The pid sequence is quiesceSupervisor, shared with Resolve (#1472). A state
// `cenci babysit stop` left (status stopped) has no agent and no budget: Reset
// refuses it with the re-arm hint.
//
// The supervisor has no SIGTERM handler, so its deferred lock removal never
// runs and Reset removes the lock itself. refusal is the CLI's agent check
// (babysitAgentRefusal); it lives in package main, so it is passed in and
// consulted before anything is written or signalled.
//
// Arming goes through Run's arming branch, which a supervisor child skips, so
// Reset refuses when CENCI_BABYSIT_SUPERVISOR is set. Accepted race: a reset
// that lands between another arm's parent save and its child taking the lock
// (pid 0, no lock yet) can start a second child, but the child's O_EXCL lock
// open fails, so only one supervisor survives. The gone path accepts the same
// race: a child that takes the lock after clearStaleLock found none loses its
// O_EXCL open to whichever supervisor Reset starts, or the reverse. Likewise
// clearStaleLock reads the lock and then removes it by path, so a lock created
// by a concurrent arm between the read and the remove can be deleted too; the
// losing child's O_EXCL open is the backstop.
func Reset(pr, explicit string, refusal func(agent string) string) error {
	return ResetTo(pr, explicit, ResetTarget{}, refusal)
}

// ResetTarget is the launch target a reset is asked to take (#1711): the
// `--session`, `--tmux-socket` and `--backend` (#1682) flags. Any field may be
// empty, and an empty one keeps the recorded value.
type ResetTarget struct{ Session, TmuxSocket, Backend string }

// resolvedTarget is the launch target a reset settled on and where it came from
// ("from flags", "recorded" or "from enrollment"); source is "" when the reset
// leaves the recorded target as it is, without probing it.
type resolvedTarget struct{ backend, session, socket, endpoint, source string }

// ResetTo is Reset with a launch target (#1711), resolved inside the check that
// runs before anything is signalled or written, so a refusal changes nothing:
//   - `--backend herdr` (#1682): Herdr Core, with the endpoint resolved again.
//   - no flags, a recorded Core target: that target, never probed ("recorded").
//   - tmux flags: taken as given (a missing half keeps the recorded value), never
//     probed, source "from flags". A socket alone needs a recorded session.
//   - `--backend tmux` with no recorded session: the current pane's session, else
//     a refusal naming `--session`.
//   - no flags, neither a session nor a backend: no probe and no target line; the
//     re-arm applies the ordinary arm rule.
//   - no flags, a recorded session: that target when it is live ("recorded"); else
//     the repo's enrolled configured-mode session when it is live on the dedicated
//     socket ("from enrollment"); else a refusal naming `--session` and
//     `--tmux-socket`. A probe that errors refuses the same way: a reset never
//     guesses the target is live.
//
// The chosen target is saved with the cleared budget and hold, printed as
// `launch target: session "<s>" on <socket> (<source>)` or `launch target: Herdr
// Core (<source>)`, and passed to the re-arm.
func ResetTo(pr, explicit string, target ResetTarget, refusal func(agent string) string) error {
	cleanPR := strings.TrimPrefix(pr, "#")
	if os.Getenv("CENCI_SANDBOX") == "1" {
		return fmt.Errorf("not reset: the babysit supervisor runs on the host and its retry budget can only be reset there; run `cenci babysit reset %s` from a host tmux pane", cleanPR)
	}
	if os.Getenv("CENCI_BABYSIT_SUPERVISOR") != "" {
		return errors.New("not reset: cannot re-arm from inside a babysit supervisor; run `cenci babysit reset` from a host tmux pane")
	}
	if n, err := strconv.Atoi(cleanPR); err != nil || n <= 0 {
		return errors.New("PR must be a positive integer")
	}
	if target.TmuxSocket != "" && !tmux.ValidSocket(target.TmuxSocket) {
		return fmt.Errorf("--tmux-socket must be an absolute path with no tab or newline, got %q", target.TmuxSocket)
	}
	dir, err := stateDir(explicit)
	if err != nil {
		return err
	}
	repo, err := repository()
	if err != nil {
		return err
	}
	path := statePath(dir, repo, cleanPR)

	var chosen resolvedTarget
	s, err := quiesceSupervisor(path, cleanPR, func(s State) error {
		if stoppedFeedbackOnly(s) {
			return fmt.Errorf("PR #%s is stopped: it has no agent or retry budget to reset; re-arm it with cenci babysit %s --agent <claude|codex>", cleanPR, cleanPR)
		}
		if refusal != nil {
			if reason := refusal(s.Agent); reason != "" {
				return &classifiedError{class: ErrAgentRefused, msg: reason}
			}
		}
		var err error
		chosen, err = resolveResetTarget(repo, cleanPR, s, target)
		return err
	})
	if err != nil {
		return err
	}

	if chosen.source != "" {
		s.LaunchBackend, s.LaunchEndpoint = chosen.backend, chosen.endpoint
		s.LaunchSession, s.LaunchSocket = chosen.session, chosen.socket
	}
	s.TargetGoneTicks, s.HoldReason, s.HoldDetail = 0, "", ""
	s.FixAttempts = 0
	s.ConflictFixAttempts = 0
	s.RepairPending = false
	s.LastRepairedSHA = ""
	s.ConflictNotifiedSHA = ""
	s.CIRepairPaused = false
	s.CICapNotified = false
	s.CIRepairTracked = false
	s.BranchUpdate = nil
	s.PID, s.PIDStart = 0, ""
	s.UpdatedAt = time.Now().UTC()
	if err := save(path, s); err != nil {
		return fmt.Errorf("any supervisor for PR #%s was stopped, but the retry budget was not reset and nothing was re-armed: %w; fix the cause, then re-arm with cenci babysit %s --agent %s", cleanPR, err, cleanPR, s.Agent)
	}

	fmt.Printf("Reset the retry budget for PR #%s.\n", cleanPR)
	if chosen.source != "" {
		where := describeTarget(chosen.session, chosen.socket)
		if chosen.backend == refinerun.BackendHerdr {
			where = "Herdr Core"
		}
		fmt.Printf("launch target: %s (%s)\n", where, chosen.source)
	}
	if err := armedOrErr(reArm(dir, repo, cleanPR, s)); err != nil {
		return fmt.Errorf("budget reset for PR #%s but not re-armed: %w; re-arm with cenci babysit %s --agent %s", cleanPR, err, cleanPR, s.Agent)
	}
	return nil
}

// resolveResetTarget is ResetTo's target decision for the state s read before
// anything was signalled (see ResetTo for the order). It writes nothing and
// signals nothing; every refusal names both flags.
func resolveResetTarget(repo, pr string, s State, target ResetTarget) (resolvedTarget, error) {
	session, socket := s.LaunchSession, s.LaunchSocket
	tmuxFlags := target.Session != "" || target.TmuxSocket != ""
	switch {
	case target.Backend == refinerun.BackendHerdr:
		return resolvedTarget{backend: refinerun.BackendHerdr, source: "from flags"}, nil
	case target.Backend == "" && !tmuxFlags && s.LaunchBackend == refinerun.BackendHerdr:
		return resolvedTarget{backend: refinerun.BackendHerdr, endpoint: s.LaunchEndpoint, source: "recorded"}, nil
	}
	if tmuxFlags {
		if target.Session != "" {
			session = target.Session
		}
		if target.TmuxSocket != "" {
			socket = target.TmuxSocket
		}
		if session == "" {
			return resolvedTarget{}, fmt.Errorf("PR #%s recorded no tmux session to pair --tmux-socket with; pass --session <name> as well", pr)
		}
		return resolvedTarget{backend: refinerun.BackendTmux, session: session, socket: socket, source: "from flags"}, nil
	}
	if session == "" {
		if target.Backend == "" {
			return resolvedTarget{}, nil
		}
		t, err := resolveLaunchTarget(Options{Backend: refinerun.BackendTmux})
		if err != nil {
			return resolvedTarget{}, err
		}
		return resolvedTarget{backend: t.backend, session: t.session, socket: t.socket, source: "from flags"}, nil
	}
	choose := "pass --session <name> --tmux-socket <path> to choose the target"
	liveSession, liveSocket, source, err := liveOrEnrolledTarget(repo, session, socket)
	switch {
	case errors.Is(err, errNoLiveTarget):
		return resolvedTarget{}, fmt.Errorf("the recorded launch target (%s) is gone and no enrolled session is live on the dedicated tmux socket; %s", describeTarget(session, socket), choose)
	case err != nil:
		return resolvedTarget{}, fmt.Errorf("cannot tell whether the recorded launch target (%s) is live: %w; %s", describeTarget(session, socket), err, choose)
	}
	return resolvedTarget{backend: refinerun.BackendTmux, session: liveSession, socket: liveSocket, source: source}, nil
}

// stoppedFeedbackOnly reports whether s is what `cenci babysit stop` leaves
// behind (#1472): feedback bookkeeping with no agent, budget or supervisor. Reset
// has nothing to zero or re-arm in it, and Resolve writes it without re-arming.
func stoppedFeedbackOnly(s State) bool { return s.Status == "stopped" }

// recordedOptions are the arm options s recorded: its agent, polling interval
// (defaultResetInterval when none was recorded) and launch target.
func recordedOptions(dir, pr string, s State) Options {
	interval := time.Duration(s.IntervalSeconds) * time.Second
	if s.IntervalSeconds <= 0 {
		interval = defaultResetInterval
	}
	return Options{PR: pr, Agent: s.Agent, Interval: interval, StateDir: dir, Session: s.LaunchSession, TmuxSocket: s.LaunchSocket, Dir: s.LaunchDir,
		Backend: s.LaunchBackend, CoreEndpoint: s.LaunchEndpoint}
}

// reArm starts a supervisor for s's PR in repo, the repository its caller already
// resolved, with the settings s recorded.
func reArm(dir, repo, pr string, s State) (ArmResult, error) {
	return runWith(recordedOptions(dir, pr, s), armStart{repo: repo})
}

// quiesceSupervisor is the verify/terminate/lock/re-read sequence Reset and
// Resolve share (#1472): it reads the state at path strictly, lets check refuse
// before anything is signalled or written, and leaves no supervisor running and
// no lock behind, returning the state the caller may now rewrite. Its states:
//   - no state file: ErrNoSupervisor. An unreadable one: an error wrapping
//     ErrStateUnreadable, text and path as readStateStrict gives them.
//   - a recorded pid that statePIDVerified confirms is sent SIGTERM and awaited
//     (terminateAndWait, which verifies it again first and refuses a live one that
//     no longer passes), its lock removed, and the state re-read: the supervisor
//     may have saved while it was dying, and rewriting the first read would
//     overwrite that save.
//   - a pid that is provably gone: nothing is signalled, the stale lock is
//     cleared (a live or unparseable one refuses) and the first read stays
//     current; a stderr note says so.
//   - a live pid that is not confirmed as ours: refused, state and lock
//     untouched.
//   - no pid: a lock file still refuses ("supervisor already running"), saying
//     who it names, that it is empty, or why it could not be read.
func quiesceSupervisor(path, pr string, check func(State) error) (State, error) {
	lockPath := path + ".lock"
	s, err := readStateStrict(path)
	if errors.Is(err, os.ErrNotExist) {
		return State{}, &classifiedError{class: ErrNoSupervisor, cause: err, msg: fmt.Sprintf("no supervisor found for PR #%s", pr)}
	}
	if err != nil {
		return State{}, &classifiedError{class: ErrStateUnreadable, cause: err, msg: err.Error()}
	}
	if check != nil {
		if err := check(s); err != nil {
			return State{}, err
		}
	}

	if s.PID > 0 {
		verified := func() bool { return statePIDVerified(s.PID, s.PIDStart, pr) }
		// reset and each form of resolve share this refusal, so the retry names no command.
		refused := refusedPID(ErrSupervisorUnverified, s.PID, cmp.Or(s.Repo, "this repository"), pr, "run this command again")
		if !verified() {
			if !processGone(s.PID) {
				return State{}, refused
			}
			if err := clearStaleLock(lockPath, pr); err != nil {
				return State{}, err
			}
			fmt.Fprintln(os.Stderr, staleStateNote(s.PID, pr))
			return s, nil
		}
		if err := terminateAndWait(s.PID, pr, verified); err != nil {
			if errors.Is(err, errUnverifiedAtSignal) {
				return State{}, refused
			}
			return State{}, err
		}
		if err := os.Remove(lockPath); err != nil && !os.IsNotExist(err) {
			return State{}, err
		}
		fresh, err := readStateStrict(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return State{}, err
		case err != nil:
			return State{}, &classifiedError{class: ErrStateUnreadable, cause: err, msg: err.Error()}
		}
		return fresh, nil
	}
	owner, err := os.ReadFile(lockPath)
	switch {
	case os.IsNotExist(err):
		return s, nil
	case err != nil:
		return State{}, fmt.Errorf("supervisor already running for PR #%s (the lock file could not be read: %w)", pr, err)
	}
	return State{}, errors.New(lockHeldText(pr, strings.TrimSpace(string(owner))))
}

// errUnverifiedAtSignal is terminateAndWait's refusal: the pid is live but failed
// the check repeated just before the signal. Each caller turns it into its own
// classified error.
var errUnverifiedAtSignal = errors.New("supervisor failed verification before the signal")

// terminateAndWait sends SIGTERM to the supervisor pid its caller verified and polls
// processOwned until it is gone or resetExitWait elapses. It opens the process
// handle first, repeats the caller's check and signals through that handle (#2070),
// so on Linux with pidfd support a pid reused after the check cannot be signalled;
// elsewhere the gap is only narrowed. A process that exited by then counts as
// stopped; a live one that fails the check is errUnverifiedAtSignal, unsignalled.
func terminateAndWait(pid int, pr string, verified func() bool) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if !verified() {
		// Signal 0 asks about the process the handle holds, not the pid number.
		if errors.Is(proc.Signal(syscall.Signal(0)), os.ErrProcessDone) {
			return nil
		}
		return errUnverifiedAtSignal
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("stop pid %d: %w", pid, err)
	}
	deadline := time.Now().Add(resetExitWait)
	for processOwned(pid, pr) {
		if !time.Now().Before(deadline) {
			return fmt.Errorf("supervisor for PR #%s did not exit within %s of SIGTERM; its state was not changed", pr, resetExitWait)
		}
		time.Sleep(resetPollInterval)
	}
	return nil
}
