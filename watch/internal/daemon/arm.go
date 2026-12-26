package daemon

import (
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/babysit"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ipc"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/sandbox"
)

// Stable nack reason constants for a rejected babysit-arm request (#1094).
// These are plain exported Go string constants, not CENCI-* error codes
// (auto-adopted answer #6): the ticket says "stable reason", the client
// relays it verbatim, and internal/errcode is scoped to user-facing
// diagnose/launch findings, not wire payloads. Each validation category gets
// its own reason so a caller can tell a bad PR from a bad repo from a bad
// agent apart.
const (
	// ReasonInvalidPR is returned when the request's PR is not a positive
	// integer (zero, negative, non-numeric, or empty).
	ReasonInvalidPR = "PR must be a positive integer"
	// ReasonInvalidRepo is returned when the request's repo is not shaped
	// like a single "owner/repo" pair.
	ReasonInvalidRepo = "repo must be owner/repo-shaped"
	// ReasonInvalidAgent is returned when the request's agent is outside the
	// closed set parseBabysitArgs accepts (watch/babysit_cmd.go:41).
	ReasonInvalidAgent = "agent must be one of claude, codex, opencode"
	// ReasonInvalidInterval is returned when the request's Interval falls
	// outside [armIntervalMin, armIntervalMax] -- the daemon's own validation
	// gate must not forward an unbounded, container-supplied duration to
	// armSpawn and rely solely on babysit.Run's downstream clamping.
	ReasonInvalidInterval = "interval must be between 1m and 1h"
	// ReasonInvalidTmuxPane is returned when the request's non-empty TmuxPane
	// does not match tmux's own pane-id grammar (%<digits>) -- TmuxPane crosses
	// the container->host trust boundary and must be shape-validated like
	// PR/Repo/Agent before ever reaching armSpawn. An empty TmuxPane has its own
	// reason, ReasonArmNoTmuxPane.
	ReasonInvalidTmuxPane = "tmux pane must match %<digits>"
	// ReasonArmLaunchIdentityMissing is returned when the request carries no
	// launch ID at all (#1601): a client older than cenci-watch 2.60.7, or a
	// launch with no recorded ID. Clients relay it verbatim, so it names the
	// recovery.
	ReasonArmLaunchIdentityMissing = "arm request carried no sandbox launch identity; run cenci update on the host, relaunch this sandbox, then arm again"
	// ReasonArmNoTmuxPane is returned when the request carries a well-formed
	// launch ID and an empty TmuxPane (#1601). Interim until #1682 admits
	// paneless arms.
	ReasonArmNoTmuxPane = "arming from a sandbox terminal with no tmux pane, such as Herdr Core, is not supported yet; run cenci babysit for this PR on the host"
	// ReasonHostRepoResolutionUnavailable is the default armSpawn seam's
	// nack reason (#1094 Goal: an interim state strictly better than today,
	// because the container-side supervisor it replaces never worked).
	// newDaemon's constructor always defaults to this seam (defaultArmSpawn);
	// Run installs the real resolver (#1095's hostArmSpawn, armspawn.go).
	ReasonHostRepoResolutionUnavailable = "host repo resolution unavailable"

	// -- #1095: hostArmSpawn's own nack reasons, alongside the validation
	// reasons above. Same conventions: plain exported string constants (not
	// CENCI-* codes), no host paths or runtime output -- the client relays
	// them verbatim, and the nack crosses the container<-host trust boundary
	// (#1095 auto-adopted answer #6).

	// ReasonArmRateLimited is returned when the daemon's own in-process
	// spawn-rate token bucket has no tokens left. It is the *first* check in
	// hostArmSpawn, before any pane/repo resolution work, so an over-rate
	// request never burns a cross-runtime inspect, a git remote resolution,
	// a tmux lookup, or a fork/exec (#1095 Decisions). Carries no counts or
	// retry-after timestamps -- retry is always safe.
	ReasonArmRateLimited = "arm requests are rate limited"
	// ReasonArmPaneUnresolvable is returned when the request's TmuxPane
	// cannot be resolved to a live tmux session (an empty
	// `tmux display-message` result, or the underlying command failing to
	// run at all for a reason other than the resolution budget expiring).
	ReasonArmPaneUnresolvable = "tmux pane could not be resolved to a session"
	// ReasonArmHostRepoNotFound is returned when the host repo cannot be
	// matched (hostrepo.ErrNoMatch): the verified launch's own container is not
	// running, has no /workspace mount, or its origin does not name the
	// request's repo (hostrepo.ResolveContainer) -- on the arm path through the
	// pane binding (#1135), on stop/status through the pane binding or an
	// Active refine-run record (#1835), where a record whose own repo is not
	// the requested one is refused with it too, before any inspect.
	ReasonArmHostRepoNotFound = "host repo could not be resolved"
	// ReasonArmHostRepoAmbiguous maps hostrepo.ErrAmbiguous: more than one
	// distinct host checkout matching the repo. Only hostrepo.Resolve's
	// every-container scan can produce it, and no daemon path calls it: arm and
	// stop/status resolve the one container their verified launch records
	// (#1135, #1835), so no request is refused with it today.
	ReasonArmHostRepoAmbiguous = "host repo is ambiguous"
	// ReasonArmHostRepoProbeFailed is returned when the host-repo resolution
	// fails for any reason other than ErrNoMatch/ErrAmbiguous (a failed or
	// unparsable container-runtime inspect, wrapped ErrMalformedInspect
	// included) -- fail closed, never guessed (#1095 Decisions).
	ReasonArmHostRepoProbeFailed = "host repo resolution failed"
	// ReasonArmResolutionTimedOut is returned when the pane or host-repo
	// resolution work does not complete inside hostArmSpawn's own bounded
	// budget (comfortably inside ipc.armResponseDeadline).
	ReasonArmResolutionTimedOut = "host repo resolution timed out"
	// ReasonArmSpawnFailed is returned when the resolved-and-validated
	// request could not actually be turned into a running detached
	// supervisor (selfexe resolution failure, or the armStartBabysit seam
	// itself failing to start the process). Like every reason it carries no
	// host detail; the path and error go only to the always-on host log.
	ReasonArmSpawnFailed = "failed to spawn host babysit supervisor"

	// ReasonArmCapabilityUnavailable is returned when no capability predicate
	// was injected (#1215): defaults refuse, so a daemon built without the
	// query nacks every arm request instead of guessing. An agent missing a
	// required workflow is nacked with babysit.CapabilityRefusal's own text,
	// which names the agent and the workflow.
	ReasonArmCapabilityUnavailable = "babysit capability check unavailable"

	// -- #1135: the launch binding and the live-supervisor caps. Same
	// conventions as above: plain constants, no host detail, and never the
	// launch ID.

	// ReasonArmLaunchUnverified is returned for every failure to verify a launch
	// identity the request did carry, whichever check failed: a non-empty
	// launch_id that fails sandbox.ValidLaunchID, a pane with no well-formed
	// @cenci-launch-id, a pane launch ID that differs from the request's, a
	// malformed pane read, and a pane whose @cenci-container or @cenci-runtime
	// fails the sandbox validators. One reason for all of them tells the caller
	// nothing about which check failed. An absent launch_id is
	// ReasonArmLaunchIdentityMissing instead.
	ReasonArmLaunchUnverified = "arm request could not be matched to its sandbox launch"
	// ReasonArmSupervisorCapReached is returned when a new (repo, PR) would
	// exceed armRepoSupervisorCap live supervisors for its repo or
	// armHostSupervisorCap on the host, counting the babysit state directory
	// plus this daemon's own arms that are spawning but not yet visible. A
	// re-arm of a (repo, PR) that is already live or spawning is never refused
	// with it. Carries no counts; the hint covers an unreadable state file that counts.
	ReasonArmSupervisorCapReached = "arm supervisor limit reached; an unreadable babysit state file for the repo also counts, see cenci babysit list on the host"
	// ReasonArmSupervisorCountUnavailable is returned when the host babysit
	// state directory cannot be listed (for example permission denied): the cap
	// cannot be checked, so the arm is refused rather than guessed
	// (watch/docs/error-handling.md default-deny). A missing directory counts
	// as zero and is not this reason. babysit's recovery entry shares the text
	// (babysit.SupervisorCountUnavailableReason), so the two cannot drift.
	ReasonArmSupervisorCountUnavailable = babysit.SupervisorCountUnavailableReason

	// -- #1786: the forwarded arm's acknowledgement. Same conventions as above:
	// plain constants, no host detail (no path, no pid, no launch ID), never built
	// from a record's or an error's text. The ipc.ArmResponse.Outcome says which
	// outcome a reason belongs to: pending for ReasonArmInFlight and
	// ReasonArmUnconfirmed, refused for every other one below.

	// ReasonArmInFlight is the pending reply to a delivery of an arm whose earlier
	// delivery is still under way (a requested record with a live requester, or a
	// pending one with a live child): nothing is spawned for it.
	ReasonArmInFlight = "another arm of this PR is in flight"
	// ReasonArmUnconfirmed is the pending reply when the bounded wait ended with the
	// supervisor not yet confirmed. The record stays requested or pending and the
	// supervisor may still confirm it: the follow-up is `cenci babysit status`.
	ReasonArmUnconfirmed = "the supervisor has not confirmed ownership yet"
	// ReasonArmChildExited refuses an arm whose spawned process exited before it
	// confirmed ownership (written to the record by the reaper), and is the fixed
	// reason answered for a record refused with any text this daemon did not write:
	// a stored reason is relayed only when it is one of the daemon's own, so an
	// arbitrary record text can never carry host data into a sandbox.
	ReasonArmChildExited = "the supervisor process exited before it confirmed ownership; see the supervisor log"
	// ReasonArmNotAdopted refuses an arm whose spawned process exited while the
	// daemon's record was still requested by the daemon itself: the child never took
	// the record over (it armed another repository, or died first).
	ReasonArmNotAdopted = "the spawned process exited without taking over the arm"
	// ReasonArmRecordUnreadable refuses an arm whose supervision record is not
	// trusted or does not decode, before or during the wait. No process is started
	// for it and the record is never rewritten.
	ReasonArmRecordUnreadable = "the supervision record is unreadable"
	// ReasonArmRecordUnavailable refuses an arm whose supervision record could not
	// be written or read for any reason other than being unreadable.
	ReasonArmRecordUnavailable = "the supervision record is unavailable"
	// ReasonArmRecordMoved refuses an arm whose record vanished or changed
	// generation during the wait: another arm owns the PR now.
	ReasonArmRecordMoved = "the supervision record moved on to another arm"
	// ReasonArmSupervisionStopped refuses an arm whose record was stopped during the
	// wait; a stopped supervision is never answered confirmed, even one that had
	// confirmed first.
	ReasonArmSupervisionStopped = "the supervision was stopped before the arm was acknowledged"
	// ReasonArmOwnerNotLive refuses an arm whose record is confirmed but whose
	// recorded owner is no longer running.
	ReasonArmOwnerNotLive = "the supervisor recorded as owner is not running"
)

// armRefused is the one nack every arm refusal is built from: ok false, outcome
// refused (#1786) and a fixed reason. A refusal tied to a supervision record adds
// that record's generation to the copy it returns.
func armRefused(reason string) ipc.ArmResponse {
	return ipc.ArmResponse{OK: false, Reason: reason, Outcome: ipc.ArmOutcomeRefused}
}

// armRepoPattern matches a single "owner/repo" pair shaped like GitHub's own
// owner/repo charset: an owner segment (alphanumeric, starting with an
// alphanumeric, hyphens allowed, up to 39 chars) and a repo segment
// (alphanumeric, dot, underscore, hyphen, up to 100 chars). This is
// intentionally tighter than a bare "^[^/]+/[^/]+$" split, which would admit
// "../..", leading-dash segments, embedded spaces, and control characters.
var armRepoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// armTmuxPanePattern matches tmux's own pane-id grammar: a literal "%"
// followed by 1-9 digits (e.g. "%0", "%42"). TmuxPane crosses the
// container->host trust boundary unvalidated otherwise, despite reaching
// d.armSpawn and, downstream, host tmux commands.
var armTmuxPanePattern = regexp.MustCompile(`^%[0-9]{1,9}$`)

// armIntervalMin and armIntervalMax bound ArmRequest.Interval at the
// daemon's own validation gate -- babysit.Run clamps downstream, but that
// clamping doesn't belong to this gate, so the gate must not forward an
// out-of-bounds, container-supplied duration to armSpawn unchecked.
const (
	armIntervalMin = time.Minute
	armIntervalMax = time.Hour
)

// armAgents is the closed set parseBabysitArgs accepts
// (watch/babysit_cmd.go:41), duplicated here rather than imported because
// internal/daemon must not import package main.
var armAgents = map[string]bool{"claude": true, "codex": true, "opencode": true}

// defaultArmSpawn is newDaemon's default armSpawn seam: it nacks every
// otherwise-valid request (#1094 Goal). Run installs the real resolver
// (#1095's d.hostArmSpawn, armspawn.go) so newDaemon-based tests keep
// defaulting to this seam and never shell out.
func defaultArmSpawn(ipc.ArmRequest) ipc.ArmResponse {
	return armRefused(ReasonHostRepoResolutionUnavailable)
}

// handleArmRequest validates a forwarded babysit-arm request and, only once
// validation passes, delegates to the injectable armSpawn seam -- fail
// closed: any validation failure nacks with a stable reason and never
// invokes armSpawn (#1094 Decisions). Every reject branch logs under
// cfg.Verbose (watch/docs/hook-events.md).
//
// This executes on the ipc.EventReceiver's connection goroutine, not
// d.loop -- it must stay pure over d.cfg/d.armSpawn (both set once at
// construction) and never touch d.sessions/d.pending/d.attention.
func (d *Daemon) handleArmRequest(req ipc.ArmRequest) ipc.ArmResponse {
	n, err := strconv.Atoi(req.PR)
	if err != nil || n <= 0 {
		d.logArmReject(req, ReasonInvalidPR)
		return armRefused(ReasonInvalidPR)
	}
	if !armRepoPattern.MatchString(req.Repo) || isArmRepoDotSegment(req.Repo) {
		d.logArmReject(req, ReasonInvalidRepo)
		return armRefused(ReasonInvalidRepo)
	}
	if !armAgents[req.Agent] {
		d.logArmReject(req, ReasonInvalidAgent)
		return armRefused(ReasonInvalidAgent)
	}
	if reason := sandbox.AgentDisabledReason(req.Agent); reason != "" {
		d.logArmReject(req, reason)
		return armRefused(reason)
	}
	if d.armCapable == nil {
		d.logArmReject(req, ReasonArmCapabilityUnavailable)
		return armRefused(ReasonArmCapabilityUnavailable)
	}
	if reason := babysit.CapabilityRefusal(req.Agent, d.armCapable); reason != "" {
		d.logArmReject(req, reason)
		return armRefused(reason)
	}
	if req.Interval < armIntervalMin || req.Interval > armIntervalMax {
		d.logArmReject(req, ReasonInvalidInterval)
		return armRefused(ReasonInvalidInterval)
	}
	// The order of the next four checks decides which reason a request that is
	// wrong in several ways gets. An empty pane passes this first one: it is
	// judged last, after the launch identity.
	if req.TmuxPane != "" && !armTmuxPanePattern.MatchString(req.TmuxPane) {
		d.logArmReject(req, ReasonInvalidTmuxPane)
		return armRefused(ReasonInvalidTmuxPane)
	}
	if req.LaunchID == "" {
		d.logArmReject(req, ReasonArmLaunchIdentityMissing)
		return armRefused(ReasonArmLaunchIdentityMissing)
	}
	// The launch ID's shape (#1135), before any tmux, runtime or git call;
	// armSpawn then matches it against the pane's own recorded ID.
	if !sandbox.ValidLaunchID(req.LaunchID) {
		d.logArmReject(req, ReasonArmLaunchUnverified)
		return armRefused(ReasonArmLaunchUnverified)
	}
	if req.TmuxPane == "" {
		d.logArmReject(req, ReasonArmNoTmuxPane)
		return armRefused(ReasonArmNoTmuxPane)
	}
	// The pane's server socket crosses the same trust boundary as the pane id
	// (#1431). A rejected value becomes empty -- the daemon's ambient server and
	// today's supervisor argv -- never a nack, and its description never echoes a
	// malformed value.
	var socketRejection string
	req.TmuxSocket, socketRejection = d.sanitizeTmuxSocket(req.TmuxSocket)
	if socketRejection != "" && d.cfg.Verbose {
		log.Printf("arm: rejected pr=%q repo=%q agent=%q: tmux_socket %s, using the default server", req.PR, req.Repo, req.Agent, socketRejection)
	}
	// Forward the canonicalized decimal form, not the raw validated string --
	// strconv.Atoi accepts "+42"/"0042" as valid but the raw string would
	// reach armSpawn un-canonicalized otherwise.
	req.PR = strconv.Itoa(n)
	return d.armSpawn(req)
}

// isArmRepoDotSegment reports whether req.Repo's owner or repo segment is
// exactly "." or ".." -- armRepoPattern's character classes permit those as
// sub-strings within a longer name, so this is an explicit equality check
// after the regex match, not a regex lookaround.
func isArmRepoDotSegment(repo string) bool {
	owner, name, found := strings.Cut(repo, "/")
	if !found {
		return false
	}
	return owner == "." || owner == ".." || name == "." || name == ".."
}

// logArmReject logs a validation-reject branch under cfg.Verbose
// (watch/docs/hook-events.md rule 2). It names the PR, repo and agent only,
// never the launch ID (#1135).
func (d *Daemon) logArmReject(req ipc.ArmRequest, reason string) {
	if !d.cfg.Verbose {
		return
	}
	log.Printf("arm: rejected pr=%q repo=%q agent=%q: %s", req.PR, req.Repo, req.Agent, reason)
}
