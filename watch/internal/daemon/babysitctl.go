package daemon

// Ticket #1390: the daemon half of the forwarded `cenci babysit stop` and
// `cenci babysit status`. Because a container can thereby cause a host process
// to receive SIGTERM, every reply carries only fixed reason text -- never a
// host path, a PID or command output.
//
// Ticket #1835: a request is admitted only from a host-verified sandbox launch
// -- the #1135 pane binding (bindPaneLaunch) when it carries a pane, an Active
// refine-run record looked up by its launch ID (refinerun.Store.LookupLaunch)
// otherwise -- and only for the repo resolved from that launch's own container
// (hostrepo.ResolveContainer) and allowed by the host enrollment of its checkout
// (#2112). The forwarded seams then refuse a state file
// recorded for another repo (babysit.StopForwarded/StatusForwarded). Every log
// line carries only the PR, the repo, the fixed reason and a fixed step label.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// Nack reasons specific to the stop/status control requests (#1390). Like the
// arm reasons in arm.go they are plain exported constants (not CENCI-* codes)
// that a client relays verbatim, so none may carry host detail. The two
// ...Fmt reasons embed only the PR number the caller itself supplied.
const (
	// ReasonBabysitControlUnavailable is the inert default seam's nack:
	// newDaemon leaves the stop/status seams unwired so newDaemon-based tests
	// never read or signal real host state.
	ReasonBabysitControlUnavailable = "babysit control unavailable"
	// ReasonBabysitNoSupervisorFmt is the nack for a PR with no host state
	// file (P20); the client prints it after "not stopped: ".
	ReasonBabysitNoSupervisorFmt = "no supervisor found for PR #%d"
	// ReasonBabysitStopUnverified is the nack when stop cannot prove which
	// supervisor to end, and signalled and changed nothing: the state or the
	// supervision record names a PID that is not the recorded supervisor, a lock
	// with no live state PID may belong to another one, or the record is
	// unreadable.
	ReasonBabysitStopUnverified = "the recorded supervisor process could not be verified"
	// ReasonBabysitStopFailed is the nack for any other stop failure.
	ReasonBabysitStopFailed = "failed to stop the host supervisor"
	// ReasonBabysitStateUnreadableFmt is the nack for an unreadable or
	// corrupt state file; unlike the host error it never names the path.
	ReasonBabysitStateUnreadableFmt = "babysit state for PR #%d could not be read"
	// ReasonBabysitStatusFailed is the nack for any other status failure.
	ReasonBabysitStatusFailed = "failed to read the host supervisor status"
	// ReasonBabysitControlLaunchUnverified is the nack for every launch-identity
	// failure of a stop/status request (#1835), whichever check failed: a
	// launch_id that is absent (an older client) or malformed, a malformed
	// tmux_pane, a pane that is gone, untagged or carries another launch ID, a
	// pane container or runtime option that fails the sandbox validators, and,
	// for a paneless request, no Active refine-run record carrying the ID (none,
	// two, Exited, Starting, Unknown, an unreachable Herdr Core, an unreadable
	// store) or a record whose container or runtime fails the validators. One
	// reason for all of them, like ReasonArmLaunchUnverified, tells the caller
	// nothing about which check failed.
	ReasonBabysitControlLaunchUnverified = "babysit control request could not be matched to its sandbox launch"
)

// babysitKindArm is the request kind verifyBabysitLaunch gets for a forwarded arm
// (bindArmLaunch); the other kinds are "stop" and "status".
const babysitKindArm = "arm"

// errBabysitControlUnavailable is what the inert default seams return.
var errBabysitControlUnavailable = errors.New("babysit control seam not installed")

// babysitLaunchSeams are the probes of the refine-run store installHostSeams'
// launch lookup opens. The zero value is the real probes; tests substitute
// fakes so the suite never reads a real tmux server, container or Herdr Core.
var babysitLaunchSeams refinerun.Seams

// defaultBabysitLaunchLookup is newDaemon's inert launch lookup: never a match,
// so a newDaemon-based daemon never reads a real refine-run store.
func defaultBabysitLaunchLookup(context.Context, string) (refinerun.LaunchMatch, error) {
	return refinerun.LaunchMatch{Reason: "launch lookup not installed"}, nil
}

// hostBabysitLaunchLookup is the real launch lookup installHostSeams wires: the
// refine-run store at refinerun.Dir(), opened on each call so a state home
// resolved after the daemon started is still the one read.
func hostBabysitLaunchLookup(ctx context.Context, launchID string) (refinerun.LaunchMatch, error) {
	return refinerun.New(refinerun.Dir(), refinerun.Options{Seams: babysitLaunchSeams}).LookupLaunch(ctx, launchID)
}

func defaultBabysitStop(string, int) error { return errBabysitControlUnavailable }

func defaultBabysitStatus(string, int) (ipc.BabysitStatus, error) {
	return ipc.BabysitStatus{}, errBabysitControlUnavailable
}

// hostBabysitStop is the real stop seam: the host's default state directory,
// through the forwarded entry point, which refuses a state recorded for another
// repo with babysit.ErrRepoNotOwned before any side effect (#1835).
func hostBabysitStop(repo string, pr int) error {
	return babysit.StopForwarded(repo, strconv.Itoa(pr), "")
}

// hostBabysitStatus is the real status seam, through the forwarded entry point
// (#1835: no status for a state recorded for another repo). The status it returns
// is relayed into a sandbox, where ipc.BabysitStatus is path-free by contract, so
// the launch-target hold's detail -- it names the host socket and the recovery
// command -- is cleared and only the reason travels (#1711). Every other hold's
// detail is a path-free template (the merge-repair attempts, a capacity refusal
// cut at its leading clause) and is relayed with the reason (#1713). The host CLI
// prints the full detail itself.
func hostBabysitStatus(repo string, pr int) (ipc.BabysitStatus, error) {
	st, err := babysit.StatusForwarded(repo, strconv.Itoa(pr), "")
	if st.HoldReason == babysit.LaunchTargetMissingReason {
		st.HoldDetail = ""
	}
	return st, err
}

// handleBabysitStop validates a forwarded stop and, only once admission
// (admitBabysitControl) passes, delegates to the babysitStop seam. It runs on
// the ipc.EventReceiver's connection goroutine, not d.loop: it reads only d.cfg,
// d.ctlLimiter (mutex-guarded), the tmux socket checks and the seam fields, all
// set once at construction, and never touches d.sessions/d.pending/d.attention.
func (d *Daemon) handleBabysitStop(req ipc.BabysitStopRequest) ipc.BabysitStopResponse {
	n, reason := d.admitBabysitControl("stop", req)
	if reason != "" {
		return ipc.BabysitStopResponse{OK: false, Reason: reason}
	}
	if err := d.babysitStop(req.Repo, n); err != nil {
		reason = stopFailureReason(err, n)
		d.logBabysitControlReject("stop", req.PR, req.Repo, reason, "stop/status seam: "+seamFailureClass(err))
		return ipc.BabysitStopResponse{OK: false, Reason: reason}
	}
	return ipc.BabysitStopResponse{OK: true}
}

// handleBabysitStatus is handleBabysitStop's counterpart for status.
func (d *Daemon) handleBabysitStatus(req ipc.BabysitStatusRequest) ipc.BabysitStatusResponse {
	// The two request types have identical fields and tags (ipc/event.go).
	n, reason := d.admitBabysitControl("status", ipc.BabysitStopRequest(req))
	if reason != "" {
		return ipc.BabysitStatusResponse{OK: false, Reason: reason}
	}
	status, err := d.babysitStatus(req.Repo, n)
	if err != nil {
		reason = statusFailureReason(err, n)
		d.logBabysitControlReject("status", req.PR, req.Repo, reason, "stop/status seam: "+seamFailureClass(err))
		return ipc.BabysitStatusResponse{OK: false, Reason: reason}
	}
	return ipc.BabysitStatusResponse{OK: true, Status: &status}
}

// admitBabysitControl runs the checks both control requests share, in this
// order (#1835 P5), and returns the canonical PR number or a non-empty nack
// reason (already logged):
//
//  1. a positive-integer PR;
//  2. an owner/repo-shaped repo (no dot segments);
//  3. a control-bucket token, taken before any pane read, record lookup or
//     container inspect, so an over-rate request costs nothing;
//  4. a host-verified launch (verifyBabysitLaunch): the pane binding for a
//     request with a pane, else an Active refine-run record;
//  5. the repo resolved from that launch's own container
//     (armResolveContainerRepo), which must be the requested repo and allowed
//     by the host enrollment of that checkout (armResolveEnrolledRepo, #2112).
//
// Steps 4 and 5 share armSpawnBudget; a deadline that passed during either is
// the timeout reason. The resolved directory is discarded, and a resolution
// error is never logged: both can name host paths, which must never reach a
// reply.
func (d *Daemon) admitBabysitControl(kind string, req ipc.BabysitStopRequest) (int, string) {
	n, err := strconv.Atoi(req.PR)
	if err != nil || n <= 0 {
		d.logBabysitControlReject(kind, req.PR, req.Repo, ReasonInvalidPR, "")
		return 0, ReasonInvalidPR
	}
	if !armRepoPattern.MatchString(req.Repo) || isArmRepoDotSegment(req.Repo) {
		d.logBabysitControlReject(kind, req.PR, req.Repo, ReasonInvalidRepo, "")
		return 0, ReasonInvalidRepo
	}
	if !d.ctlLimiter.take() {
		d.logBabysitControlReject(kind, req.PR, req.Repo, ReasonArmRateLimited, "")
		return 0, ReasonArmRateLimited
	}

	ctx, cancel := context.WithTimeout(context.Background(), armSpawnBudget)
	defer cancel()

	runtime, container, reason, step := d.verifyBabysitLaunch(ctx, kind, req)
	if reason == "" && ctx.Err() != nil {
		reason, step = ReasonArmResolutionTimedOut, "launch verification"
	}
	if reason != "" {
		d.logBabysitControlReject(kind, req.PR, req.Repo, reason, step)
		return 0, reason
	}

	_, step, err = armResolveEnrolledRepo(ctx, runtime, container, req.Repo)
	if err == nil && ctx.Err() != nil {
		step, err = "container resolution", ctx.Err()
	}
	if err != nil {
		reason = armHostRepoFailureReason(err)
		d.logBabysitControlReject(kind, req.PR, req.Repo, reason, step)
		return 0, reason
	}
	return n, ""
}

// verifyBabysitLaunch is admission step 4: it binds the request to a
// host-verified sandbox launch and returns that launch's own runtime and
// container, or a nack reason with the fixed step label it failed at.
//
// A request that carries a pane is judged by the pane binding alone
// (bindPaneLaunch on the sanitized socket): a failed pane check never falls
// back to the record lookup, so a caller gets only one way in, and a malformed
// pane is refused before any read. A paneless request needs an Active
// refine-run record carrying its launch ID whose container and runtime pass the
// sandbox validators and whose own repo is the requested one (compared
// case-insensitively, before any inspect: the record's repo is host-written).
// An arm also needs that record to be a Herdr Core run (#2111), since its
// supervisor is started on Core; stop and status act on an existing supervisor
// and accept either backend.
//
// Every identity failure is the one ReasonBabysitControlLaunchUnverified; only a
// deadline is told apart, as ReasonArmResolutionTimedOut. The launch ID is
// never logged, and no tmux, store or probe error text is.
func (d *Daemon) verifyBabysitLaunch(ctx context.Context, kind string, req ipc.BabysitStopRequest) (runtime, container, reason, step string) {
	if !sandbox.ValidLaunchID(req.LaunchID) {
		return "", "", ReasonBabysitControlLaunchUnverified, "launch id"
	}
	if req.TmuxPane != "" {
		if !armTmuxPanePattern.MatchString(req.TmuxPane) {
			return "", "", ReasonBabysitControlLaunchUnverified, "pane id"
		}
		// A rejected socket becomes "", the daemon's ambient server, as for arm;
		// its description can name a host path, so it is never logged here.
		socket, rejection := d.sanitizeTmuxSocket(req.TmuxSocket)
		if rejection != "" && d.cfg.Verbose {
			log.Printf("babysit-%s: pr=%q repo=%q: tmux_socket rejected, using the default server", kind, req.PR, req.Repo)
		}
		info, binding, _ := bindPaneLaunch(ctx, socket, req.TmuxPane, req.LaunchID)
		switch binding {
		case paneBound:
			return info.runtime, info.container, "", ""
		case paneTimedOut:
			return "", "", ReasonArmResolutionTimedOut, "pane read"
		case paneUnresolvable:
			return "", "", ReasonBabysitControlLaunchUnverified, "pane read"
		}
		return "", "", ReasonBabysitControlLaunchUnverified, "pane binding"
	}

	m, _ := d.babysitLaunchLookup(ctx, req.LaunchID)
	switch {
	case ctx.Err() != nil:
		return "", "", ReasonArmResolutionTimedOut, "launch lookup: " + m.Reason
	case !m.Matched:
		return "", "", ReasonBabysitControlLaunchUnverified, "launch lookup: " + m.Reason
	case !sandbox.IsSandboxContainerName(m.Container) || !sandbox.ValidLaunchRuntime(m.Runtime):
		return "", "", ReasonBabysitControlLaunchUnverified, "launch record"
	case kind == babysitKindArm && m.Backend != refinerun.BackendHerdr:
		return "", "", ReasonBabysitControlLaunchUnverified, "launch record backend"
	case !strings.EqualFold(m.Repo, req.Repo):
		return "", "", ReasonArmHostRepoNotFound, "launch record repo"
	}
	return m.Runtime, m.Container, "", ""
}

// seamFailureClass is the fixed label of a stop/status seam error's sentinel
// class, for the host log: the error's own text names state paths and PIDs.
func seamFailureClass(err error) string {
	switch {
	case errors.Is(err, babysit.ErrNoSupervisor):
		return "no supervisor"
	case errors.Is(err, babysit.ErrRepoNotOwned):
		return "repo not owned"
	case errors.Is(err, babysit.ErrSupervisorUnverified):
		return "supervisor unverified"
	case errors.Is(err, babysit.ErrStateUnreadable):
		return "state unreadable"
	case errors.Is(err, babysit.ErrStopFailed):
		return "stop failed"
	case errors.Is(err, errBabysitControlUnavailable):
		return "unavailable"
	default:
		return "unclassified"
	}
}

// stopFailureReason maps a StopForwarded error to its fixed reason. The error
// text names paths and PIDs and never leaves the daemon. A state recorded for
// another repo (ErrRepoNotOwned) is, for the verified repo, no supervisor at
// all, and says nothing about the other repo's state.
func stopFailureReason(err error, pr int) string {
	switch {
	case errors.Is(err, babysit.ErrNoSupervisor), errors.Is(err, babysit.ErrRepoNotOwned):
		return fmt.Sprintf(ReasonBabysitNoSupervisorFmt, pr)
	case errors.Is(err, babysit.ErrSupervisorUnverified):
		return ReasonBabysitStopUnverified
	case errors.Is(err, babysit.ErrStateUnreadable):
		return fmt.Sprintf(ReasonBabysitStateUnreadableFmt, pr)
	case errors.Is(err, errBabysitControlUnavailable):
		return ReasonBabysitControlUnavailable
	default:
		return ReasonBabysitStopFailed
	}
}

// statusFailureReason maps a StatusForwarded error to its fixed reason, with
// stopFailureReason's ErrRepoNotOwned rule.
func statusFailureReason(err error, pr int) string {
	switch {
	case errors.Is(err, babysit.ErrNoSupervisor), errors.Is(err, babysit.ErrRepoNotOwned):
		return fmt.Sprintf(ReasonBabysitNoSupervisorFmt, pr)
	case errors.Is(err, babysit.ErrStateUnreadable):
		return fmt.Sprintf(ReasonBabysitStateUnreadableFmt, pr)
	case errors.Is(err, errBabysitControlUnavailable):
		return ReasonBabysitControlUnavailable
	default:
		return ReasonBabysitStatusFailed
	}
}

// logBabysitControlReject logs a rejected or failed control request under
// cfg.Verbose (watch/docs/hook-events.md rule 2). A line carries only the PR,
// the repo, the fixed reason and step, a fixed label of where it failed (#1835
// P9): never the launch ID, and never raw tmux, store, hostrepo or babysit error
// text, which can name socket paths, state paths or PIDs. Host operators run the
// host CLI for full detail.
func (d *Daemon) logBabysitControlReject(kind, pr, repo, reason, step string) {
	if !d.cfg.Verbose {
		return
	}
	if step != "" {
		log.Printf("babysit-%s: rejected pr=%q repo=%q: %s (%s)", kind, pr, repo, reason, step)
		return
	}
	log.Printf("babysit-%s: rejected pr=%q repo=%q: %s", kind, pr, repo, reason)
}
